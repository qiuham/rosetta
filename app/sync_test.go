package app_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/app"
	"rosetta/catalog"
	"rosetta/config"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakecodex"

	"rosetta/testsupport/pluginids"
)

// logBuf 收日志，并发安全。
type logBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// newSyncEnv 建环境：extra 是插件 openai 的插件设置里另加的键（流式写法的一段，地址、model_map 已写好；空串表示不加），
// accounts 是要加的号；headers 是号自己的请求头（按号的名字），可以是 nil。
func newSyncEnv(t *testing.T, extra string, accounts []string, headers map[string]map[string]string) (*env, *logBuf) {
	t.Helper()
	e := &env{t: t, fc: fakecodex.New(t), dir: t.TempDir()}
	e.writeSyncConf(extra, `{"claude-*": gpt-6.1-sol}`)
	e.seed(accounts, headers)
	logs := &logBuf{}
	e.start(app.Options{Poll: -1, Log: slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	return e, logs
}

// writeSyncConf 写 rosetta.yaml：extra 同 newSyncEnv，modelMap 是插件 openai 的 model_map。
func (e *env) writeSyncConf(extra, modelMap string) {
	var b strings.Builder
	b.WriteString("listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n")
	if extra != "" {
		extra = ", " + extra
	}
	fmt.Fprintf(&b, "plugin_settings:\n  openai: {base_url: %q, token_url: %q, model_map: %s, transport: websocket%s}\n",
		e.fc.URL+"/backend-api/codex", e.fc.URL+"/oauth/token", modelMap, extra)
	b.WriteString("limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}\n")
	e.write("rosetta.yaml", b.String())
}

// call 调一个管理地址，返回状态码和正文。
func (e *env) call(method, path string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, nil)
	req.Header.Set("X-Api-Key", testKey)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	return res.StatusCode, string(readAll(e.t, res.Body))
}

// 没写模型白名单（按号的清单接，没起后台的自动补拉）：清单没拉到时不接模型，错误文字点名清单还没拉到的号；
// POST /sync 拉到以后能接；/status 有每个号的清单数；写数据库不触发热加载。
func TestModelsAutoAndManualSync(t *testing.T) {
	e, _ := newSyncEnv(t, "", []string{"cx01", "cx02"}, nil)
	// 发上游的模型名，不发 claude-*。
	res := e.post(context.Background(), strings.Replace(round1Body(), "claude-sonnet-4-5", "gpt-6.1-sol", 1))
	body := string(readAll(t, res.Body))
	if res.StatusCode != http.StatusBadRequest || !strings.Contains(body, "没有号接模型 gpt-6.1-sol；号 cx01、cx02 的模型清单还没拉到（新号会自动拉") {
		t.Fatalf("清单没拉到时：%d %s", res.StatusCode, body)
	}

	if st, b := e.call(http.MethodPost, "/sync?plugin=nope"); st != http.StatusNotFound {
		t.Fatalf("点名不存在的插件：%d %s", st, b)
	}
	before := e.gw.Loader.Status()
	st, b := e.call(http.MethodPost, "/sync")
	var sync struct {
		Plugins []struct {
			Plugin   string
			Accounts []struct {
				Account string
				Count   int
				Models  []struct{ Slug, Visibility, MinVersion string }
			}
		}
	}
	if err := json.Unmarshal([]byte(b), &sync); err != nil || st != http.StatusOK {
		t.Fatalf("/sync：%d %s", st, b)
	}
	i := -1
	for j, p := range sync.Plugins {
		if p.Plugin == pluginids.OpenAI {
			i = j
		}
	}
	if i < 0 {
		t.Fatalf("/sync：%s", b)
	}
	u := sync.Plugins[i]
	if len(u.Accounts) != 2 ||
		u.Accounts[0].Count != len(fakecodex.DefaultModels) || u.Accounts[1].Models[len(fakecodex.DefaultModels)-1].Visibility != "hide" {
		t.Fatalf("/sync：%s", b)
	}
	checkStoredNoReload(t, e, before)
	checkAfterSync(t, e)
}

// checkStoredNoReload：同步结果写进了数据库，而写数据库不触发重新加载配置。
func checkStoredNoReload(t *testing.T, e *env, before config.Status) {
	t.Helper()
	if ms, err := e.gw.Store.AccountModels(context.Background()); err != nil || len(ms) != 2 {
		t.Fatalf("模型清单没写进数据库：%d %v", len(ms), err)
	}
	if err := e.gw.Loader.Reload(); err != nil {
		t.Fatal(err)
	}
	if after := e.gw.Loader.Status(); after.Attempts != before.Attempts || after.Version != before.Version {
		t.Fatalf("写数据库不该触发重新加载：前 %+v 后 %+v", before, after)
	}
}

// checkAfterSync：拉到清单以后能接模型；Version 头跟第 1 层默认值（0.172.0）；/status 有清单数，不带清单本身。
func checkAfterSync(t *testing.T, e *env) {
	t.Helper()
	e.fc.Push(fakecodex.Text("resp_1", "好的。"))
	res := e.post(context.Background(), round1Body())
	content, _ := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != http.StatusOK || len(content) != 1 {
		t.Fatalf("拉到清单以后：%d %v", res.StatusCode, content)
	}
	r := e.responses()[0]
	if upstreamBody(t, r)["model"] != "gpt-6.1-sol" || r.Header.Get("Version") != "0.172.0" ||
		r.Header.Get("User-Agent") != "codex_exec/0.172.0 (Ubuntu 22.4.0; x86_64) xterm-256color (codex_exec; 0.172.0)" {
		t.Fatalf("上游请求：%v %v", upstreamBody(t, r)["model"], r.Header)
	}

	_, s := e.call(http.MethodGet, "/status")
	for _, want := range []string{`"plugin":"` + pluginids.OpenAI + `"`, `"account":"cx02"`, fmt.Sprintf(`"count":%d`, len(fakecodex.DefaultModels))} {
		if !strings.Contains(s, want) {
			t.Fatalf("/status 应含 %s：%s", want, s)
		}
	}
	if strings.Contains(s, `"slug"`) {
		t.Fatalf("/status 不带清单本身：%s", s)
	}
}

// 自动补拉（Catalog.Run）：号还没有清单时 rosetta 自己拉一次，不用手动同步；拉清单的 client_version 和 Version 头
// 是转换器照的版本号（official.yaml 的 0.172.0），和发对话一样。之后加的号（数据库里多一个号）也补上。
func TestAutoFillModels(t *testing.T) {
	e, _ := newSyncEnv(t, "", []string{"cx01"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.gw.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitModels := func(id string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			for _, r := range codexReport(e).Accounts {
				if r.Account == id && r.FetchedAt != "" {
					return
				}
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("号 %s 的清单没自动拉到：%+v", id, e.gw.Catalog.Reports(false))
	}
	waitModels("cx01")
	var models []fakecodex.Recorded
	for _, r := range e.fc.Requests() {
		if strings.HasSuffix(r.Path, "/models") {
			models = append(models, r)
		}
	}
	if len(models) != 1 || models[0].Header.Get("Version") != "0.172.0" {
		t.Fatalf("自动补拉应该拉 1 次，用转换器照的版本号：%d 次 %v", len(models), models)
	}
	// 命令行加号（rosetta account add）：另一个进程写数据库，这里另开一个连接写
	st, err := sqlite.Open(context.Background(), filepath.Join(e.dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := app.AddAccount(context.Background(), st, e.gw.Loader.Current(), store.Account{ID: "cx02", Plugin: pluginids.OpenAI}, fakeCred("cx02")); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	waitModels("cx02")
	// 管理网页加号：服务进程自己写数据库
	if err := app.AddAccount(context.Background(), e.gw.Store, e.gw.Loader.Current(), store.Account{ID: "cx03", Plugin: pluginids.OpenAI}, fakeCred("cx03")); err != nil {
		t.Fatal(err)
	}
	waitModels("cx03")
	if ms, _ := e.gw.Catalog.AccountModels(account.Account{ID: "cx03", Plugin: pluginids.OpenAI}); !slices.Contains(ms, "gpt-6.1-sol") {
		t.Fatal("号的清单应该拉到")
	}
}

// 写了模型白名单（通配）、号的清单里没有要发的模型：照常发，写一条带请求编号的 Warn。
func TestUnlistedModelWarns(t *testing.T) {
	e, logs := newSyncEnv(t, `models: ["gpt-*"]`, []string{"cx01"}, nil)
	e.writeSyncConf(`models: ["gpt-*"]`, `{"*": gpt-9-test}`)
	if err := e.gw.Loader.Reload(); err != nil {
		t.Fatal(err)
	}
	e.fc.Push(fakecodex.Text("resp_1", "好的。"), fakecodex.Text("resp_2", "好的。"))
	_ = readAll(t, e.post(context.Background(), round1Body()).Body)
	if strings.Contains(logs.String(), "不在号的模型清单里") {
		t.Fatal("清单还没拉到时不该警告")
	}
	_, _ = e.call(http.MethodPost, "/sync")
	_ = readAll(t, e.post(context.Background(), round1Body()).Body)
	var line string
	for l := range strings.Lines(logs.String()) {
		if strings.Contains(l, "不在号的模型清单里") {
			line = l
		}
	}
	if !strings.Contains(line, "level=WARN") || !strings.Contains(line, "model=gpt-9-test") || !strings.Contains(line, "req=") {
		t.Fatalf("Warn 日志：%q", line)
	}
	if n := len(e.responses()); n != 2 {
		t.Fatalf("两次都应照常发：%d", n)
	}
}

// 请求头的层：replace_headers 去掉身份档案；pass_headers 转客户端头；号的 headers 盖过插件设置的；固定头盖不掉。
// 插件设置的 headers 是选项的写法（名字、值的列表，不换 {version}）；号的头是映射，值里的 {version} 换成版本号。
func TestHeaderLayersEndToEnd(t *testing.T) {
	e, _ := newSyncEnv(t, `models: ["gpt-*"], replace_headers: true, pass_headers: ["x-trace-*"], `+
		`headers: [{name: User-Agent, value: "mine/0.172.0"}, {name: X-Who, value: plugin}]`,
		[]string{"cx01"}, map[string]map[string]string{"cx01": {"X-Who": "cx01-{version}"}})
	e.fc.Push(fakecodex.Text("resp_1", "好的。"))
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/messages", strings.NewReader(round1Body()))
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("X-Trace-Id", "t-{version}")
	req.Header.Set("X-Other", "no")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = readAll(t, res.Body)
	_ = res.Body.Close()
	h := e.responses()[0].Header
	if h.Get("User-Agent") != "mine/0.172.0" || h.Get("X-Who") != "cx01-0.172.0" || h.Get("X-Other") != "" || h.Get("X-Api-Key") != "" {
		t.Fatalf("上游收到的头：%v", h)
	}
	bearer(t, e.responses()[0], "test-access-cx01")
	t.Run("replace_headers 和 pass_headers", func(t *testing.T) {
		if h.Get("X-Trace-Id") != "t-{version}" || h.Get("Originator") != "" || h.Get("Version") != "" {
			t.Fatalf("上游收到的头：%v", h)
		}
	})
}

// codexReport 是插件 openai 的模型清单报告。
func codexReport(e *env) catalog.Report {
	for _, r := range e.gw.Catalog.Reports(false) {
		if r.Plugin == pluginids.OpenAI {
			return r
		}
	}
	e.t.Fatal("没有插件 openai 的报告")
	return catalog.Report{}
}
