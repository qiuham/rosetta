package app_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/app"
	"rosetta/sdk/sse"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakecodex"
	"rosetta/testsupport/pluginids"
)

const testKey = "test-client-key"

// env 是一套端到端环境：假 Codex 服务 + 网关，数据库是临时目录里的 SQLite。
// 配置只用选项：插件 openai 的插件设置里 model_map 把 claude-* 换成 gpt-6.1-sol；删计费头、错误表是 Codex 转换器的默认值。
type env struct {
	t   *testing.T
	fc  *fakecodex.Server
	gw  *app.Gateway
	srv *httptest.Server
	dir string
}

// conf 是 newEnv 的可选配置。零值用默认值。
type conf struct {
	limits  string           // rosetta.yaml 的 limits 一行；空串用默认值
	options string           // 插件 openai 的插件设置里另加的选项行（每行前面空 6 格，写进去时去掉 2 格），接在 model_map 后面
	now     func() time.Time // 可选注入时钟
}

// newEnv 建环境。accounts 是账号名。
func newEnv(t *testing.T, accounts []string, c conf) *env {
	t.Helper()
	e := &env{t: t, fc: fakecodex.New(t), dir: t.TempDir()}
	limits := c.limits
	if limits == "" {
		limits = "limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}\n"
	}
	var b strings.Builder
	b.WriteString("listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n")
	fmt.Fprintf(&b, "plugin_settings:\n  openai:\n    models: [\"gpt-*\"]\n    base_url: %q\n    token_url: %q\n",
		e.fc.URL+"/backend-api/codex", e.fc.URL+"/oauth/token")
	b.WriteString("    model_map: {\"claude-*\": gpt-6.1-sol}\n")
	if !strings.Contains(c.options, "transport:") {
		b.WriteString("    transport: websocket\n") // 订阅号的官方形状：WebSocket（假上游不是 chatgpt.com，所以写明）
	}
	b.WriteString(outdent(c.options))
	b.WriteString(limits)
	e.write("rosetta.yaml", b.String())
	e.seed(accounts, nil)
	e.start(app.Options{Poll: -1, Now: c.now})
	return e
}

// outdent 去掉每行开头的 2 格（以前选项写在 upstreams[].options 下面，多缩进一层）。
func outdent(s string) string {
	lines := strings.SplitAfter(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimPrefix(l, "  ")
	}
	return strings.Join(lines, "")
}

// seed 在数据库里加 key tester 和账号。账号的凭据是假的：令牌是 test-access-<账号>，1 小时后过期。
// headers 是账号自己的请求头（按账号编号），可以是 nil。
func (e *env) seed(accounts []string, headers map[string]map[string]string) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(e.dir, "data", "rosetta.db"))
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddUser(ctx, store.User{Name: "tester", Enabled: true}); err != nil {
		e.t.Fatal(err)
	}
	if err := st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte(testKey)), User: "tester"}); err != nil {
		e.t.Fatal(err)
	}
	for _, a := range accounts {
		if err := st.AddAccount(ctx, store.Account{ID: a, Plugin: "openai", Headers: headers[a], Enabled: true}, fakeCred(a)); err != nil {
			e.t.Fatal(err)
		}
	}
}

// fakeCred 是一个假凭据：令牌是 test-access-<账号>，1 小时后过期。
func fakeCred(acct string) store.Credential {
	return store.Credential{AccessToken: "test-access-" + acct, RefreshToken: "test-refresh-" + acct,
		AccountID: "acct-" + acct, ExpiresAt: time.Now().Add(time.Hour), State: store.StateOK}
}

// start 建网关和 HTTP 服务，测试结束时关掉。
func (e *env) start(o app.Options) {
	pluginids.Seed(e.t, e.dir)
	gw, err := app.New(e.dir, o)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = gw.Close() })
	e.gw = gw
	e.srv = httptest.NewServer(gw.Handler)
	e.t.Cleanup(e.srv.Close)
}

func (e *env) write(name, body string) {
	p := filepath.Join(e.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// cred 读数据库里账号的凭据。
func (e *env) cred(acct string) store.Credential {
	c, err := e.gw.Store.Credential(context.Background(), acct)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// eventually 等 cond 成立，最多 5 秒（请求记录、用量是异步写的）。
func (e *env) eventually(what string, cond func() bool) {
	e.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			e.t.Fatalf("等了 5 秒还没有：%s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// post 发一个 /v1/messages 请求，会话是 sess-e2e-1。
func (e *env) post(ctx context.Context, body string) *http.Response {
	e.t.Helper()
	return e.postSession(ctx, "sess-e2e-1", body)
}

// postSession 发一个 /v1/messages 请求，会话标识是 session（同一个会话粘在同一个号上）。
func (e *env) postSession(ctx context.Context, session, body string) *http.Response {
	e.t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.srv.URL+"/v1/messages", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("X-Claude-Code-Session-Id", session)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = res.Body.Close() })
	return res
}

// responses 返回假服务收到的模型请求（不含刷新令牌的请求）。
func (e *env) responses() []fakecodex.Recorded {
	var out []fakecodex.Recorded
	for _, r := range e.fc.Requests() {
		if strings.HasSuffix(r.Path, "/responses") {
			out = append(out, r)
		}
	}
	return out
}

func (e *env) tokenRequests() int {
	n := 0
	for _, r := range e.fc.Requests() {
		if strings.HasSuffix(r.Path, "/oauth/token") {
			n++
		}
	}
	return n
}

// bearer 断言请求带的令牌。失败信息不打印令牌原文。
func bearer(t *testing.T, r fakecodex.Recorded, want string) {
	t.Helper()
	if r.Header.Get("Authorization") != "Bearer "+want {
		t.Fatalf("Authorization 不是想要的令牌（值是 ***）")
	}
}

// sseEvents 读完 SSE 回复，返回事件名和解析好的 data。
func sseEvents(t *testing.T, body io.Reader) []sseEvent {
	t.Helper()
	rd := sse.NewReader(body)
	var out []sseEvent
	for {
		ev, err := rd.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if ev.Name == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal(ev.Data.Bytes(), &m); err != nil {
			t.Fatalf("事件 %s 的 data 不是 JSON：%s", ev.Name, ev.Data.Bytes())
		}
		out = append(out, sseEvent{Name: ev.Name, Data: m})
	}
}

type sseEvent struct {
	Name string
	Data map[string]any
}

// block 是从 SSE 拼回来的一个内容块。
type block map[string]any

// assemble 把 SSE 事件拼回 Messages 的 content 数组和停止原因，和 Claude Code 自己拼的方式一样。
func assemble(t *testing.T, evs []sseEvent) ([]block, string) {
	t.Helper()
	var blocks []block
	var args []string
	stop := ""
	for _, ev := range evs {
		switch ev.Name {
		case "content_block_start":
			b := block(ev.Data["content_block"].(map[string]any))
			blocks = append(blocks, b)
			args = append(args, "")
		case "content_block_delta":
			i := int(ev.Data["index"].(float64))
			args[i] = applyDelta(blocks[i], ev.Data["delta"].(map[string]any), args[i])
		case "message_delta":
			stop, _ = ev.Data["delta"].(map[string]any)["stop_reason"].(string)
		}
	}
	for i, b := range blocks {
		if b["type"] == "tool_use" && args[i] != "" {
			b["input"] = json.RawMessage(args[i])
		}
	}
	return blocks, stop
}

func applyDelta(b block, d map[string]any, args string) string {
	switch d["type"] {
	case "text_delta":
		b["text"] = str(b["text"]) + d["text"].(string)
	case "thinking_delta":
		b["thinking"] = str(b["thinking"]) + d["thinking"].(string)
	case "signature_delta":
		b["signature"] = d["signature"]
	case "input_json_delta":
		args += d["partial_json"].(string)
	}
	return args
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// upstreamBody 解析假服务收到的请求体。
func upstreamBody(t *testing.T, r fakecodex.Recorded) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// readAll 读完回复体。
func readAll(t *testing.T, r io.Reader) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
