package admin_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"rosetta/admin"
	"rosetta/app"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakecodex"
)

// 测试用的管理员 boss 的密码，和客户端 key（用户 tester）。
const (
	adminPassword = "test-admin-password"
	clientKey     = "test-client-key"
)

// start 是测试开始时的“现在”：北京时间 2026-11-20 10:30。env 的时钟可以往后拨。
var start = time.Date(2026, 11, 20, 2, 30, 0, 0, time.UTC)

// now 是 start（总览、账号这些测试按它算）。
var now = start

// env 是一套环境：假 Codex 服务 + 一个 codex 上游的网关，数据库是临时目录里的 SQLite。
type env struct {
	t     *testing.T
	srv   *httptest.Server
	st    store.Store
	clock *clock
	admin string // boss 登录后的会话 cookie
	dir   string // 配置目录
}

// clock 是能往后拨的时钟。
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// newEnv 建环境，用 boss 登录一次（e.admin）。files 是网页文件，nil 表示没构建。
// 数据库里有：管理员 boss、普通用户 tester 和他的 key；号 cx01（5 小时用量 12%）、cx02（冷却 1 小时）；
// 今天 3 个请求（1 个失败），昨天 1 个。
func newEnv(t *testing.T, files fstest.MapFS) *env {
	t.Helper()
	e := newBareEnv(t, files, true)
	e.admin = e.login("boss", adminPassword)
	return e
}

// newBareEnv 建环境，不登录。withAdmin 为假时库里没有管理员。
func newBareEnv(t *testing.T, files fstest.MapFS, withAdmin bool) *env {
	t.Helper()
	return newEnvConf(t, files, withAdmin, "")
}

// newEnvConf 同 newBareEnv，rosetta.yaml 末尾另加 extra。
func newEnvConf(t *testing.T, files fstest.MapFS, withAdmin bool, extra string) *env {
	t.Helper()
	fc := fakecodex.New(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "rosetta.yaml"), fmt.Sprintf("listen: 127.0.0.1:0\ndatabase: data/rosetta.db\n"+
		"platforms:\n  openai: {models: [\"gpt-*\"], base_url: %q, token_url: %q}\n",
		fc.URL+"/backend-api/codex", fc.URL+"/oauth/token")+extra)
	seed(t, filepath.Join(dir, "data", "rosetta.db"), withAdmin)
	if files == nil {
		files = fstest.MapFS{}
	}
	c := &clock{now: start}
	gw, err := app.New(dir, app.Options{Poll: -1, Now: c.Now, AdminFiles: files})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	srv := httptest.NewServer(gw.Handler)
	t.Cleanup(srv.Close)
	return &env{t: t, srv: srv, st: gw.Store, clock: c, dir: dir}
}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func seed(t *testing.T, path string, withAdmin bool) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if withAdmin {
		must(t, store.CreateUser(ctx, st, "boss", true, "", adminPassword))
	}
	must(t, store.CreateUser(ctx, st, "tester", false, "", ""))
	must(t, st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte(clientKey)), User: "tester"}))
	for _, id := range []string{"cx01", "cx02"} {
		must(t, st.AddAccount(ctx, store.Account{ID: id, Platform: "openai", Enabled: true}, store.Credential{
			AccessToken: "test-access-" + id, RefreshToken: "test-refresh-" + id, IDToken: "test-id-" + id,
			ExpiresAt: now.Add(time.Hour), State: store.StateOK, Email: id + "@example.invalid"}))
	}
	must(t, st.SaveCooldown(ctx, store.Cooldown{Account: "cx02", Until: now.Add(time.Hour), Reason: "window_exhausted", Rule: "r1"}))
	must(t, st.SaveUsage(ctx, []store.Usage{{Account: "cx01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 12,
		ResetAt: now.Add(2 * time.Hour)}, SeenAt: now}}))
	must(t, st.AddRequests(ctx, []store.RequestRecord{
		{At: now.Add(-26 * time.Hour), RequestID: "old", Key: "tester", Model: "gpt-6.1-sol", Platform: "openai", Account: "cx01", Status: 200},
		{At: now.Add(-2 * time.Hour), RequestID: "a", Key: "tester", Model: "gpt-6.1-sol", Platform: "openai", Account: "cx01", Status: 200},
		{At: now.Add(-time.Hour), RequestID: "b", Key: "tester", Model: "gpt-6.1-sol", Platform: "openai", Account: "cx02", Status: 429},
		{At: now.Add(-time.Minute), RequestID: "c", Key: "tester", Model: "gpt-6.1-mini", Platform: "openai", Account: "cx01", Status: 200},
	}))
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// send 发一个请求。session 不为空时带会话 cookie；header 是另加的头。返回回复（正文已读进 body）。
func (e *env) send(method, path, session, body string, header map[string]string) (*http.Response, string) {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.srv.URL+path, strings.NewReader(body))
	if session != "" {
		req.AddCookie(&http.Cookie{Name: admin.SessionCookie, Value: session})
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res, string(b)
}

// do 发一个请求，带会话 cookie session（可以为空）。返回状态码和正文。
func (e *env) do(method, path, session, body string) (int, string) {
	e.t.Helper()
	res, b := e.send(method, path, session, body, nil)
	return res.StatusCode, b
}

// tryLogin 用名字和密码登录，返回回复和拿到的会话 cookie（失败时为空）。
func (e *env) tryLogin(name, password string) (*http.Response, string, string) {
	e.t.Helper()
	body, _ := json.Marshal(map[string]string{"name": name, "password": password})
	res, b := e.send(http.MethodPost, "/api/login", "", string(body), nil)
	for _, c := range res.Cookies() {
		if c.Name == admin.SessionCookie {
			return res, b, c.Value
		}
	}
	return res, b, ""
}

// login 登录，要成功，返回会话 cookie。
func (e *env) login(name, password string) string {
	e.t.Helper()
	res, b, session := e.tryLogin(name, password)
	if res.StatusCode != http.StatusNoContent || session == "" {
		e.t.Fatalf("登录 %s：%d %s", name, res.StatusCode, b)
	}
	return session
}

// get 用 boss 的会话发 GET，要 200，正文解进 v。
func (e *env) get(path string, v any) string {
	e.t.Helper()
	code, b := e.do(http.MethodGet, path, e.admin, "")
	if code != http.StatusOK {
		e.t.Fatalf("GET %s：%d %s", path, code, b)
	}
	if err := json.Unmarshal([]byte(b), v); err != nil {
		e.t.Fatalf("GET %s 的正文：%v\n%s", path, err, b)
	}
	return b
}

var getPaths = []string{"/api/whoami", "/api/overview", "/api/accounts", "/api/requests",
	"/api/types", "/api/users", "/api/keys"}

// 转换器：按名字排序列出编进程序的每个上游转换器，带选项的 JSON Schema 和第 1 层默认值；不含凭据。
func TestConverters(t *testing.T) {
	e := newEnv(t, nil)
	var body struct {
		Converters []struct {
			Name   string `json:"name"`
			Auth   string `json:"auth"`
			Schema struct {
				Properties map[string]struct {
					Default any `json:"default"`
				} `json:"properties"`
			} `json:"schema"`
			Defaults map[string]any `json:"defaults"`
		} `json:"converters"`
	}
	var names []string
	for _, path := range []string{"platform/anthropic", "platform/google", "platform/openai", "platform/deepseek", "client/antigravity_cli", "client/claude_code", "client/codex_cli"} {
		body.Converters = nil
		raw := e.get("/api/types/"+path, &body)
		if strings.Contains(raw, "test-access") || strings.Contains(raw, "test-refresh") {
			t.Error("正文里有凭据")
		}

		for _, c := range body.Converters {
			names = append(names, c.Name)
			if c.Name == "codex" {
				if c.Defaults["client_version"] != "0.180.0" || c.Schema.Properties["client_version"].Default != "0.180.0" {
					t.Errorf("codex 的默认值：%v；Schema 的 client_version：%+v", c.Defaults, c.Schema.Properties["client_version"])
				}
				// TLS 档案（通用选项 tls）：Schema 里有，默认值是 Codex 0.180.0 的档案（套件第一个 0x1302 = 4866）。
				tls, _ := c.Defaults["tls"].(map[string]any)
				if cs, _ := tls["cipher_suites"].([]any); len(cs) != 10 || cs[0] != 4866.0 || tls["shuffle_extensions"] != true {
					t.Errorf("codex 默认的 tls：%v", c.Defaults["tls"])
				}
			}
			if c.Auth == "" {
				continue // 客户端转换器：没有 tls 这些上游的选项
			}
			// Schema 都有 tls（通用选项）；照官方客户端的转换器默认写了档案，deepseek 的三个不写（Go 默认握手）。
			wantTLS := !strings.HasPrefix(c.Name, "deepseek-")
			if _, ok := c.Schema.Properties["tls"]; !ok || (c.Defaults["tls"] != nil) != wantTLS {
				t.Errorf("%s：Schema 要有 tls；默认值写没写档案 %v（要 %v）", c.Name, c.Defaults["tls"] != nil, wantTLS)
			}
		}
	}
	if got := strings.Join(names, " "); got != "anthropic-key anthropic-sub antigravity codex deepseek-chat deepseek-claude deepseek-responses antigravity_cli claude_code codex_cli" {
		t.Errorf("转换器：%s", got)
	}
}

// 鉴权：没登录、会话不对回 401；客户端 key（不管放哪个头）不算登录；登录了回 200。
func TestAuth(t *testing.T) {
	e := newEnv(t, nil)
	for _, p := range getPaths {
		for session, want := range map[string]int{"": 401, "wrong": 401, e.admin: 200} {
			if code, b := e.do(http.MethodGet, p, session, ""); code != want {
				t.Errorf("GET %s 带 %q：%d，要 %d：%s", p, session, code, want, b)
			}
		}
	}
	for _, h := range []map[string]string{{"Authorization": "Bearer " + clientKey}, {"X-Api-Key": clientKey}} {
		if res, _ := e.send(http.MethodGet, "/api/overview", "", "", h); res.StatusCode != http.StatusUnauthorized {
			t.Fatalf("管理接口不认 key：%v %d", h, res.StatusCode)
		}
	}
	if code, _ := e.do(http.MethodGet, "/api/nope", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("没有的接口：%d", code)
	}
	var who struct{ Name string }
	e.get("/api/whoami", &who)
	if who.Name != "boss" {
		t.Fatalf("whoami：%+v", who)
	}
}

// 总览：号数、启用、冷却；今天（北京时间 0 点起）3 个请求 1 个失败；24 小时按小时，旧的在前。
func TestOverview(t *testing.T) {
	e := newEnv(t, nil)
	var o struct {
		Accounts, Enabled, Cooling int
		Today                      struct {
			From          string
			Total, Failed int
		}
		Hourly []struct {
			From          string
			Total, Failed int
		}
	}
	e.get("/api/overview", &o)
	if o.Accounts != 2 || o.Enabled != 2 || o.Cooling != 1 {
		t.Fatalf("号数：%+v", o)
	}
	if o.Today.From != "2026-11-20T00:00:00+08:00" || o.Today.Total != 3 || o.Today.Failed != 1 {
		t.Fatalf("今天：%+v", o.Today)
	}
	if len(o.Hourly) != 24 || o.Hourly[0].From != "2026-11-19T11:00:00+08:00" || o.Hourly[23].From != "2026-11-20T10:00:00+08:00" {
		t.Fatalf("24 小时的段：%d 段 %+v", len(o.Hourly), o.Hourly)
	}
	if h := o.Hourly; h[21].Total != 1 || h[22].Total != 1 || h[22].Failed != 1 || h[23].Total != 1 {
		t.Fatalf("按小时：%+v", h[20:])
	}
}

type accountItem struct {
	ID, Platform    string
	Auth            string
	Note, Proxy     string
	BaseURL         string `json:"base_url"`
	Format          string
	Options         string
	Headers         map[string]string
	Enabled         bool
	CredentialState string `json:"credential_state"`
	Email           string
	ExpiresAt       string `json:"expires_at"`
	Cooldown        *struct{ Until, Reason, Rule string }
	Usage           []usageJSON
}

type usageJSON struct {
	Scope         string
	WindowMinutes int     `json:"window_minutes"`
	UsedPercent   float64 `json:"used_percent"`
	ResetAt       string  `json:"reset_at"`
	SeenAt        string  `json:"seen_at"`
}

// 账号：列表带凭据状态、过期、冷却、用量；正文里没有令牌。
func TestAccounts(t *testing.T) {
	e := newEnv(t, nil)
	var b struct {
		Accounts []accountItem
	}
	raw := e.get("/api/accounts", &b)
	if strings.Contains(raw, "test-") {
		t.Fatalf("正文里有令牌：%s", raw)
	}
	if len(b.Accounts) != 2 || b.Accounts[0].Platform != "openai" || b.Accounts[0].Auth != "oauth" || b.Accounts[0].Headers == nil {
		t.Fatalf("账号：%s", raw)
	}
	checkAccounts(t, b.Accounts[0], b.Accounts[1])
}

// checkUsage：cx01 的 5 小时用量（管整个号，带看到的时刻）。
func checkUsage(t *testing.T, u usageJSON) {
	t.Helper()
	if u.Scope != "" || u.WindowMinutes != 300 || u.UsedPercent != 12 || u.ResetAt != "2026-11-20T12:30:00+08:00" || u.SeenAt != "2026-11-20T10:30:00+08:00" {
		t.Fatalf("cx01 的用量：%+v", u)
	}
}

// checkAccounts：cx01 有 5 小时用量、没冷却；cx02 在冷却、没用量。
func checkAccounts(t *testing.T, a1, a2 accountItem) {
	t.Helper()
	if a1.ID != "cx01" || a1.Platform != "openai" || a1.CredentialState != "ok" || a1.Email != "cx01@example.invalid" || a1.ExpiresAt != "2026-11-20T11:30:00+08:00" || a1.Cooldown != nil ||
		len(a1.Usage) != 1 {
		t.Fatalf("cx01：%+v", a1)
	}
	checkUsage(t, a1.Usage[0])
	if a2.Cooldown == nil || a2.Cooldown.Reason != "window_exhausted" || a2.Cooldown.Until != "2026-11-20T11:30:00+08:00" || len(a2.Usage) != 0 {
		t.Fatalf("cx02：%+v", a2)
	}
}

// 改账号（PATCH，同 rosetta account set）：停用写“人工停用”、列表里看得到原因；启用清掉原因、撤掉冷却；改并发上限；
// 负数、不是 JSON、没有的号报错。
func TestUpdateAccount(t *testing.T) {
	e := newEnv(t, nil)
	type item struct {
		ID             string
		Enabled        bool
		MaxConcurrency int    `json:"max_concurrency"`
		Paused         bool   `json:"paused"`
		DisabledReason string `json:"disabled_reason"`
		Cooldown       *struct{ Until string }
	}
	list := func() map[string]item {
		var b struct{ Accounts []item }
		e.get("/api/accounts", &b)
		out := map[string]item{}
		for _, a := range b.Accounts {
			out[a.ID] = a
		}
		return out
	}
	if code, b := e.do(http.MethodPatch, "/api/accounts/cx02", e.admin, `{"enabled":false,"max_concurrency":2}`); code != http.StatusNoContent {
		t.Fatalf("停用：%d %s", code, b)
	}
	if a := list()["cx02"]; a.Enabled || !a.Paused || a.DisabledReason != "" || a.MaxConcurrency != 2 {
		t.Fatalf("停用以后：%+v", a)
	}
	if code, b := e.do(http.MethodPatch, "/api/accounts/cx02", e.admin, `{"enabled":true}`); code != http.StatusNoContent {
		t.Fatalf("启用：%d %s", code, b)
	}
	if a := list()["cx02"]; !a.Enabled || a.Paused || a.DisabledReason != "" || a.Cooldown != nil {
		t.Fatalf("启用以后原因、冷却都清掉：%+v", a)
	}
	for body, want := range map[string]int{`{"max_concurrency":-1}`: http.StatusBadRequest, `not json`: http.StatusBadRequest} {
		if code, _ := e.do(http.MethodPatch, "/api/accounts/cx02", e.admin, body); code != want {
			t.Errorf("%s：%d", body, code)
		}
	}
	if code, _ := e.do(http.MethodPatch, "/api/accounts/cx09", e.admin, `{"enabled":true}`); code != http.StatusNotFound {
		t.Errorf("没有的号：%d", code)
	}
}

// 改号的设置（PATCH）：和加号同一套检查，过了才写，不过就一项都不改；平台、认证方式建号后不能改。
func TestUpdateAccountSettings(t *testing.T) {
	e := newEnv(t, nil)
	if code, b := e.do(http.MethodPatch, "/api/accounts/cx02", e.admin,
		`{"note":"备注","proxy":"socks5://127.0.0.1:1080","options":"model_map: {a: b}","headers":{"X-A":"1"}}`); code != http.StatusNoContent {
		t.Fatalf("改设置：%d %s", code, b)
	}
	var b struct{ Accounts []accountItem }
	e.get("/api/accounts", &b)
	if a := b.Accounts[1]; a.Note != "备注" || a.Proxy != "socks5://127.0.0.1:1080" || a.Options != "model_map: {a: b}" ||
		a.Headers["X-A"] != "1" {
		t.Fatalf("改设置以后：%+v", a)
	}
	for body, want := range map[string]string{
		`{"platform":"anthropic"}`:          "平台和认证方式创建后不可修改",
		`{"auth":"apikey"}`:                 "平台和认证方式创建后不可修改",
		`{"options":"nope: 1"}`:             "nope",
		`{"proxy":"127.0.0.1:1"}`:           "代理",
		`{"format":"claude"}`:               "平台 OpenAI 只支持格式",
		`{"headers":{"authorization":"x"}}`: "由平台设置",
	} {
		if code, got := e.do(http.MethodPatch, "/api/accounts/cx02", e.admin, body); code != http.StatusBadRequest || !strings.Contains(got, want) {
			t.Errorf("%s：%d %s，要 400 含 %q", body, code, got, want)
		}
	}
	e.get("/api/accounts", &b)
	if a := b.Accounts[1]; a.Platform != "openai" || a.Proxy != "socks5://127.0.0.1:1080" {
		t.Fatalf("改不过的一项都不该写进去：%+v", a)
	}
}

// 账号改名（PATCH 写 id，check 写 new_id）：所有引用跟着改；重名、写法不对报错且不改；平台、认证方式照旧不能改。
func TestRenameAccount(t *testing.T) {
	e := newEnv(t, nil)
	type checkRes struct {
		OK       bool
		Problems []struct {
			Field   string `json:"field"`
			Message string `json:"message"`
		}
	}
	check := func(body string) checkRes {
		t.Helper()
		code, raw := e.do(http.MethodPost, "/api/accounts/check", e.admin, body)
		if code != http.StatusOK {
			t.Fatalf("check %s：%d %s", body, code, raw)
		}
		var r checkRes
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := check(`{"id":"cx01","new_id":"cx02"}`); r.OK || len(r.Problems) != 1 || r.Problems[0].Field != "id" || !strings.Contains(r.Problems[0].Message, "已存在") {
		t.Fatalf("重名检查：%+v", r)
	}
	if r := check(`{"id":"cx01","new_id":"bad name"}`); r.OK || len(r.Problems) != 1 || r.Problems[0].Field != "id" {
		t.Fatalf("写法检查：%+v", r)
	}
	if r := check(`{"id":"cx01","new_id":"cx01-new","note":"改名了"}`); !r.OK {
		t.Fatalf("可以改的名字：%+v", r)
	}
	if code, b := e.do(http.MethodPatch, "/api/accounts/cx01", e.admin, `{"id":"cx01-new","note":"改名了"}`); code != http.StatusNoContent {
		t.Fatalf("改名：%d %s", code, b)
	}
	var body struct{ Accounts []accountItem }
	e.get("/api/accounts", &body)
	if len(body.Accounts) != 2 || body.Accounts[0].ID != "cx01-new" || body.Accounts[0].Note != "改名了" ||
		body.Accounts[0].Email != "cx01@example.invalid" || len(body.Accounts[0].Usage) != 1 {
		t.Fatalf("改名后的账号：%+v", body.Accounts)
	}
	rs, err := e.st.Requests(context.Background(), store.RequestQuery{RequestFilter: store.RequestFilter{Account: "cx01-new"}, Limit: 10})
	if err != nil || len(rs) == 0 {
		t.Fatalf("请求记录要跟着改：%+v %v", rs, err)
	}
	if code, _ := e.do(http.MethodGet, "/api/accounts/cx01/models", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("旧名字查模型应 404：%d", code)
	}
	if code, b := e.do(http.MethodPatch, "/api/accounts/cx01-new", e.admin, `{"id":"cx02"}`); code != http.StatusConflict {
		t.Fatalf("改到已有名字应 409：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPatch, "/api/accounts/cx01-new", e.admin, `{"id":"bad name"}`); code != http.StatusBadRequest || !strings.Contains(b, "名称") {
		t.Fatalf("写法不对应 400：%d %s", code, b)
	}
	if code, _ := e.do(http.MethodPatch, "/api/accounts/cx01-new", e.admin, `{"id":"cx02"}`); code != http.StatusConflict {
		t.Fatalf("再试重名：%d", code)
	}
	// 同一事务：并发上限不合法或重名时改名和别的项都不能落地。
	if code, _ := e.do(http.MethodPatch, "/api/accounts/cx01-new", e.admin, `{"id":"cx01-bad","max_concurrency":-1}`); code != http.StatusBadRequest {
		t.Fatalf("并发负数应 400：%d", code)
	}
	if code, _ := e.do(http.MethodPatch, "/api/accounts/cx01-new", e.admin, `{"id":"cx02","max_concurrency":9}`); code != http.StatusConflict {
		t.Fatalf("改名重名应 409：%d", code)
	}
	e.get("/api/accounts", &body)
	if a := body.Accounts[0]; a.ID != "cx01-new" {
		t.Fatalf("失败不该改名：%+v", a)
	}
	// 改名和并发、启用一起写。
	if code, b := e.do(http.MethodPatch, "/api/accounts/cx01-new", e.admin, `{"id":"cx01-moved","max_concurrency":3,"enabled":false}`); code != http.StatusNoContent {
		t.Fatalf("改名并发一起写：%d %s", code, b)
	}
	var moved struct {
		Accounts []struct {
			ID             string
			MaxConcurrency int `json:"max_concurrency"`
			Enabled        bool
			Paused         bool
		}
	}
	e.get("/api/accounts", &moved)
	if a := moved.Accounts[0]; a.ID != "cx01-moved" || a.MaxConcurrency != 3 || a.Enabled || !a.Paused {
		t.Fatalf("改名并停用以后：%+v", a)
	}
}

// 导入账号和删号：和 rosetta account add/del 同一组检查；错误里不带凭据内容。
func TestImportAndDeleteAccount(t *testing.T) {
	e := newEnv(t, nil)
	good := `{"id":"cx03","platform":"openai","note":"张三的号","credentials":"{\"access_token\":\"test-access-x\",\"refresh_token\":\"test-refresh-x\"}"}`
	if code, b := e.do(http.MethodPost, "/api/accounts", e.admin, good); code != http.StatusCreated {
		t.Fatalf("导入：%d %s", code, b)
	}
	if c, err := e.st.Credential(context.Background(), "cx03", "oauth"); err != nil || c.RefreshToken != "test-refresh-x" {
		t.Fatalf("凭据没进数据库：%v", err)
	}
	if as, _ := e.st.Accounts(context.Background()); as[2].Note != "张三的号" || as[2].Platform != "openai" {
		t.Fatalf("号的设置没存：%+v", as[2])
	}
	cases := map[string]struct {
		body string
		code int
		want string
	}{
		"重号":     {good, 409, "已存在"},
		"平台不对":   {addBody("cx04", "nope", `{"access_token":"test-access-x","refresh_token":"y"}`), 400, "平台 nope 不在本程序里（有 anthropic、openai、google、deepseek、minimax、zai、moonshot、aliyun）"},
		"认证方式不收": {addBody("cx04", "openai", `{"api_key":"test-access-x"}`), 400, "平台 OpenAI 不支持 apikey 账号"},
		"几种格式没写": {addBody("ds01", "deepseek", `{"api_key":"test-access-x"}`), 400, "平台 DeepSeek 的接口格式须为"},
		"缺字段":    {addBody("cx04", "openai", `{"access_token":"test-access-x"}`), 400, "缺 refresh_token"},
		"凭据坏了":   {addBody("cx04", "openai", "{\n\"access_token\": \"test-access-x\"\n\"refresh_token\": \"y\"}"), 400, "第 3 行不是合法的 JSON"},
		"凭据不是对象": {addBody("cx04", "openai", `["test-access-x"]`), 400, "不是合法的 JSON 对象"},
		"编号写法":   {addBody("cx 4", "openai", `{"access_token":"test-access-x","refresh_token":"y"}`), 400, "字母或数字开头"},
		"缺凭据":    {addBody("cx04", "openai", ""), 400, "请填写 platform 和 credentials"},
		"代理写错":   {`{"id":"cx04","platform":"openai","proxy":"ftp://x","credentials":"{\"access_token\":\"test-access-x\",\"refresh_token\":\"y\"}"}`, 400, "代理"},
		"号的设置写错": {`{"id":"cx04","platform":"openai","options":"model_mapp: {}","credentials":"{\"access_token\":\"test-access-x\",\"refresh_token\":\"y\"}"}`, 400, "model_mapp"},
		"正文坏了":   {`{"id":`, 400, "正文要是 JSON"},
	}
	for name, c := range cases {
		code, b := e.do(http.MethodPost, "/api/accounts", e.admin, c.body)
		if code != c.code || !strings.Contains(b, c.want) || strings.Contains(b, "test-access") {
			t.Errorf("%s：%d %s，要 %d 含 %q", name, code, b, c.code, c.want)
		}
	}
	if code, b := e.do(http.MethodDelete, "/api/accounts/cx03", e.admin, ""); code != http.StatusNoContent {
		t.Fatalf("删号：%d %s", code, b)
	}
	if code, _ := e.do(http.MethodDelete, "/api/accounts/cx03", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("再删一次应 404：%d", code)
	}
}

// addBody 是导入账号的正文：凭据 JSON 的原文放在 credentials 字符串里。
func addBody(id, platform, cred string) string {
	b, _ := json.Marshal(map[string]string{"id": id, "platform": platform, "credentials": cred})
	return string(b)
}

type requestsBody struct {
	Requests []struct {
		At, Key, Model, Account string
		RequestID               string `json:"request_id"`
		Status                  int
	}
	NextCursor *string `json:"next_cursor"`
}

func ids(b requestsBody) string {
	var out []string
	for _, r := range b.Requests {
		out = append(out, r.RequestID)
	}
	return strings.Join(out, ",")
}

// 请求记录：时间倒序，按游标翻页；按 key、账号、模型、状态码、时间范围筛选；参数写错回 400。
func TestRequests(t *testing.T) {
	e := newEnv(t, nil)
	var p1, p2 requestsBody
	e.get("/api/requests?limit=3", &p1)
	if ids(p1) != "c,b,a" || p1.NextCursor == nil || p1.Requests[0].At != "2026-11-20T10:29:00+08:00" {
		t.Fatalf("第 1 页：%+v", p1)
	}
	e.get("/api/requests?limit=3&cursor="+*p1.NextCursor, &p2)
	if ids(p2) != "old" || p2.NextCursor != nil {
		t.Fatalf("第 2 页：%+v", p2)
	}
	for q, want := range map[string]string{
		"status=429":         "b",
		"account=cx01":       "c,a,old",
		"model=gpt-6.1-mini": "c",
		"key=nobody":         "",
		"from=2026-11-20T00:00:00%2B08:00&to=2026-11-20T10:00:00%2B08:00": "b,a",
	} {
		var b requestsBody
		e.get("/api/requests?"+q, &b)
		if ids(b) != want {
			t.Errorf("%s：%s，要 %s", q, ids(b), want)
		}
	}
	for _, q := range []string{"status=abc", "limit=0", "limit=201", "from=yesterday", "cursor=x"} {
		if code, _ := e.do(http.MethodGet, "/api/requests?"+q, e.admin, ""); code != http.StatusBadRequest {
			t.Errorf("%s 应回 400：%d", q, code)
		}
	}
}

// 平台、客户端和模型：列出本程序的全部类型；同步前没有清单，立即同步以后平台有模型数；详情带设置。
func TestTypesAndSync(t *testing.T) {
	e := newEnv(t, nil)
	type item struct {
		Kind, Name, Title string
		Auths, Formats    []string
		Paths, Converters []string
		ClientVersion     string `json:"client_version"`
		Accounts, Models  int
	}
	type body struct{ Types []item }
	byName := func(b body) map[string]item {
		out := map[string]item{}
		for _, x := range b.Types {
			out[x.Name] = x
		}
		return out
	}
	var before, after body
	e.get("/api/types", &before)
	var names []string
	for _, x := range before.Types {
		names = append(names, x.Kind+"/"+x.Name+"="+x.Title)
	}
	if strings.Join(names, ",") != "platform/anthropic=Anthropic,platform/openai=OpenAI,platform/google=Google,platform/deepseek=DeepSeek,"+
		"platform/minimax=MiniMax,platform/zai=Z.ai,platform/moonshot=Moonshot,platform/aliyun=阿里云,"+
		"client/claude_code=Claude Code,client/codex_cli=Codex,client/antigravity_cli=Antigravity CLI" {
		t.Fatalf("类型：%v", names)
	}
	ts := byName(before)
	cx := ts["openai"]
	if got := fmt.Sprintf("%v %v %v %s %d %d", cx.Auths, cx.Formats, cx.Converters, cx.ClientVersion, cx.Accounts, cx.Models); got != "[oauth] [responses] [codex] 0.180.0 2 0" {
		t.Fatalf("同步前的 openai：%s", got)
	}
	if cl := ts["codex_cli"]; !strings.Contains(strings.Join(cl.Paths, ","), "POST /v1/responses") || cl.Accounts != 0 {
		t.Fatalf("客户端 codex_cli：%+v", cl)
	}
	var d struct {
		Settings struct{ Value map[string]any }
	}
	e.get("/api/types/platform/openai", &d)
	if u, _ := d.Settings.Value["base_url"].(string); !strings.HasSuffix(u, "/backend-api/codex") || fmt.Sprint(d.Settings.Value["models"]) != "[gpt-*]" {
		t.Fatalf("openai 的设置：%v", d.Settings.Value)
	}
	code, b := e.do(http.MethodPost, "/api/sync", e.admin, "")
	if code != http.StatusOK {
		t.Fatalf("同步：%d %s", code, b)
	}
	must(t, json.Unmarshal([]byte(b), &after))
	if byName(after)["openai"].Models == 0 {
		t.Fatalf("同步后：%+v", byName(after)["openai"])
	}
	if code, _ := e.do(http.MethodPost, "/api/sync?platform=nope", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("没有的平台：%d", code)
	}
}

// Key：列表有名字、用户、时刻，没有 sha256；新建回明文，明文能发模型请求；改归用户；删。
func TestKeys(t *testing.T) {
	e := newEnv(t, nil)
	var list struct {
		Keys []struct{ Name, User string }
	}
	raw := e.get("/api/keys", &list)
	if len(list.Keys) != 1 || list.Keys[0].Name != "tester" || list.Keys[0].User != "tester" || strings.Contains(raw, "sha") {
		t.Fatalf("key 列表：%s", raw)
	}
	code, b := e.do(http.MethodPost, "/api/keys", e.admin, `{"name":"boss-laptop","user":"boss"}`)
	var nk struct{ Name, User, Key string }
	if code != http.StatusCreated || json.Unmarshal([]byte(b), &nk) != nil || !strings.HasPrefix(nk.Key, "rk-") || nk.User != "boss" {
		t.Fatalf("新建：%d %s", code, b)
	}
	if res, _ := e.send(http.MethodGet, "/status", "", "", map[string]string{"X-Api-Key": nk.Key}); res.StatusCode != http.StatusOK {
		t.Fatalf("新 key 应能用：%d", res.StatusCode)
	}
	for body, want := range map[string]int{`{"name":"boss-laptop","user":"boss"}`: 409, `{"name":"a b","user":"boss"}`: 400,
		`{"name":"x","user":"nobody"}`: 404, `{"name":"x"}`: 400} {
		if code, b := e.do(http.MethodPost, "/api/keys", e.admin, body); code != want {
			t.Errorf("%s：%d %s，要 %d", body, code, b, want)
		}
	}
	checkMoveKey(t, e)
}

// 自己输入的 key（照 sub2api ValidateCustomKey）：至少 16 个字符、只能有字母数字 _ -、和已有的重复回 409“已存在”；
// 建好后能发模型请求，库里只有 sha256（数据库文件里找不到原文）。
func TestCustomKey(t *testing.T) {
	e := newEnv(t, nil)
	const custom = "my-own_Key-0123456789"
	code, b := e.do(http.MethodPost, "/api/keys", e.admin, `{"name":"own","user":"boss","key":"`+custom+`"}`)
	var nk struct{ Name, User, Key string }
	if code != http.StatusCreated || json.Unmarshal([]byte(b), &nk) != nil || nk.Key != custom {
		t.Fatalf("自己输入：%d %s", code, b)
	}
	if res, _ := e.send(http.MethodGet, "/status", "", "", map[string]string{"X-Api-Key": custom}); res.StatusCode != http.StatusOK {
		t.Fatalf("自己输入的 key 应能用：%d", res.StatusCode)
	}
	checkOnlyHash(t, e, "own", custom)
	cases := []struct {
		key  string
		code int
		msg  string
	}{
		{"short-key-15chr", 400, "至少 16 个字符"},            // 15 个字符
		{"has space in the key 1", 400, "只能包含字母、数字、_ -"}, // 空格
		{"dots.are.not.allowed.1", 400, "只能包含字母、数字、_ -"},
		{"中文中文中文中文中文中文", 400, "只能包含字母、数字、_ -"}, // 36 个字节，过了长度，字符不对
		{custom, 409, "API 密钥已存在"},             // 同一个 key 换个名字
	}
	for _, c := range cases {
		body, _ := json.Marshal(map[string]string{"name": "dup", "user": "boss", "key": c.key})
		code, b := e.do(http.MethodPost, "/api/keys", e.admin, string(body))
		if code != c.code || !strings.Contains(b, c.msg) || strings.Contains(b, c.key) {
			t.Errorf("%q：%d %s，要 %d、带“%s”、不带原文", c.key, code, b, c.code, c.msg)
		}
	}
	if code, b := e.do(http.MethodPost, "/api/keys", e.admin, `{"name":"own16","user":"boss","key":"abcdefghij_-0123"}`); code != http.StatusCreated {
		t.Fatalf("正好 16 个字符应能建：%d %s", code, b)
	}
}

// checkOnlyHash：库里 name 这个 key 存的是 secret 的 sha256，数据库文件（含 -wal）里找不到 secret 原文。
func checkOnlyHash(t *testing.T, e *env, name, secret string) {
	t.Helper()
	ks, err := e.st.Keys(context.Background())
	must(t, err)
	found := false
	for _, k := range ks {
		found = found || (k.Name == name && k.SHA256 == sha256.Sum256([]byte(secret)))
	}
	if !found {
		t.Fatalf("库里应有 %s 的 sha256：%+v", name, ks)
	}
	sum := sha256.Sum256([]byte(secret))
	hashSeen := false
	for _, f := range []string{"rosetta.db", "rosetta.db-wal"} { // 还没写回主文件的在 -wal 里
		raw, err := os.ReadFile(filepath.Join(e.dir, "data", f))
		if err == nil && bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("%s 里有 key 原文", f)
		}
		hashSeen = hashSeen || bytes.Contains(raw, []byte(hex.EncodeToString(sum[:])))
	}
	if !hashSeen {
		t.Fatal("数据库文件里应找得到 sha256（不然上面没找对文件）")
	}
}

// checkMoveKey 把 boss-laptop 改归 tester，改归没有的用户回 404，再删掉。
func checkMoveKey(t *testing.T, e *env) {
	t.Helper()
	if code, b := e.do(http.MethodPatch, "/api/keys/boss-laptop", e.admin, `{"user":"tester"}`); code != http.StatusNoContent {
		t.Fatalf("改归用户：%d %s", code, b)
	}
	if ks, _ := e.st.Keys(context.Background()); len(ks) != 2 || ks[0].User != "tester" {
		t.Fatalf("改归以后：%+v", ks)
	}
	if code, _ := e.do(http.MethodPatch, "/api/keys/boss-laptop", e.admin, `{"user":"nobody"}`); code != http.StatusNotFound {
		t.Fatalf("改归没有的用户：%d", code)
	}
	if code, b := e.do(http.MethodDelete, "/api/keys/boss-laptop", e.admin, ""); code != http.StatusNoContent {
		t.Fatalf("删：%d %s", code, b)
	}
}

// 网页挂在根地址：/ 和没有对应文件的地址给 index.html；assets 长期缓存；没构建时回 503 和说明。
func TestPage(t *testing.T) {
	e := newEnv(t, fstest.MapFS{
		"index.html":       {Data: []byte("<!doctype html><title>rosetta</title>")},
		"assets/app-1.js":  {Data: []byte("console.log(1)")},
		"assets/app-1.css": {Data: []byte("body{}")},
	})
	for path, want := range map[string]string{"/": "<title>rosetta", "/assets/app-1.js": "console.log", "/accounts": "<title>rosetta"} {
		if code, b := e.do(http.MethodGet, path, "", ""); code != http.StatusOK || !strings.Contains(b, want) {
			t.Errorf("%s：%d %s", path, code, b)
		}
	}
	// 模型入口和接口不给网页：网关路由认得的、/v1/ 开头的、不是 GET 的都交给网关路由。
	for _, c := range []struct{ method, path string }{{http.MethodGet, "/v1/models"}, {http.MethodGet, "/v1/nope"}, {http.MethodPost, "/accounts"}, {http.MethodGet, "/api/nope"}} {
		if code, b := e.do(c.method, c.path, "", ""); code == http.StatusOK || strings.Contains(b, "<title>") {
			t.Errorf("%s %s 不该给网页：%d %s", c.method, c.path, code, b)
		}
	}
	res, err := http.Get(e.srv.URL + "/assets/app-1.js")
	must(t, err)
	_ = res.Body.Close()
	if !strings.Contains(res.Header.Get("Cache-Control"), "immutable") || !strings.Contains(res.Header.Get("Content-Type"), "javascript") {
		t.Fatalf("assets 的头：%v", res.Header)
	}
	bare := newBareEnv(t, nil, true)
	if code, b := bare.do(http.MethodGet, "/", "", ""); code != http.StatusServiceUnavailable || !strings.Contains(b, "scripts/build.sh") {
		t.Fatalf("没构建：%d %s", code, b)
	}
}
