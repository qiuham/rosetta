package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/app"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeapi"
	"rosetta/testsupport/pluginids"
)

// 经 app 组装的端到端测试：Claude Code 格式的请求发给假 Anthropic（apikey 号、oauth 号）和假 DeepSeek（两种地址）。
// 令牌和 key 全是假值。

// errOpts 是插件设置里另加的选项：上游回 401 时凭据算失效，刷新后同一个号再发一次（以前的 401 规则；api key 号刷新回“不刷新”，
// 核心摘除这个号、换号）。客户端的 anthropic-version、anthropic-beta 由转换器从原件转、oauth 号再补 oauth 值，
// 所以 oauth 号和 apikey 号能用同一个插件设置。
const errOpts = `{errors: [{status: 401, signal: credential_invalid}]}`

// apiEnv 是一套端到端环境：一个假上游（fakeapi）、一个插件的插件设置、数据库里的号。
type apiEnv struct {
	t   *testing.T
	fa  *fakeapi.Server
	srv *httptest.Server
	gw  *app.Gateway
}

// apiAccount 是要加的号：apikey 号的 key 是 test-api-key；oauth 号的令牌是 test-oauth-access-0、test-oauth-refresh-0。
// deepseek 的号要写格式（claude、chat 或 responses）。
type apiAccount struct {
	id     string
	auth   account.Auth
	format string
	// platform 是号的平台；空时不写
	platform string
	// key 是这个号的 API key；空时用 test-api-key（多个号要看鉴权头时写不同的）
	key string
}

// newAPIEnv 建环境。settings 是 plugin_settings 里的一项（插件名: {...} 的流式写法，{base} 换成假服务的地址），
// 插件要是 anthropic 或 deepseek，号都用这个插件；
// syntheticExtras 是合成的 subscriber_extras 资源（anthropic-sub 第 1 层默认的资源名；真的原文是官方提示，不进仓库）。
const syntheticExtras = `{"tools":{"cli":[{"name":"Artifact","description":"synthetic","input_schema":{"type":"object"}}]},` +
	`"user_email":"<system-reminder>email {email}</system-reminder>"}`

// opts 不空时是另加的选项（流式写法 {...}），并进这个插件的插件设置。
func newAPIEnv(t *testing.T, settings, opts string, accts ...apiAccount) *apiEnv {
	t.Helper()
	keys := []string{"test-api-key"}
	for _, a := range accts {
		if a.key != "" && a.key != "test-api-key" {
			keys = append(keys, a.key)
		}
	}
	e := &apiEnv{t: t, fa: fakeapi.New(t, keys...)}
	w := &env{t: t, dir: t.TempDir()}
	settings = strings.ReplaceAll(settings, "{base}", e.fa.URL)
	if opts != "" {
		settings = strings.TrimSuffix(settings, "}") + ", " + strings.TrimSuffix(strings.TrimPrefix(opts, "{"), "}") + "}"
	}
	plugin, _, _ := strings.Cut(settings, ":")
	w.write("resources/claude-code/2.1.358/subscriber-extras.json", syntheticExtras)
	w.write("rosetta.yaml", "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n  "+settings+
		"\nlimits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}\n")
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(w.dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	must(t, st.AddUser(ctx, store.User{Name: "tester", Enabled: true}))
	must(t, st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte(testKey)), User: "tester"}))
	for _, a := range accts {
		key := a.key
		if key == "" {
			key = "test-api-key"
		}
		c := store.Credential{AccessToken: key, State: store.StateOK}
		if a.auth == account.AuthOAuth {
			c = store.Credential{AccessToken: "test-oauth-access-0", RefreshToken: "test-oauth-refresh-0", ExpiresAt: time.Now().Add(time.Hour), State: store.StateOK}
			e.fa.AddOAuth(c.AccessToken, c.RefreshToken)
		}
		must(t, st.AddAccount(ctx, store.Account{ID: a.id, Plugin: plugin, Auth: a.auth, Format: a.format, Platform: a.platform, Enabled: true}, c))
	}
	_ = st.Close()
	pluginids.Seed(t, w.dir)
	gw, err := app.New(w.dir, app.Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	e.gw = gw
	e.srv = httptest.NewServer(gw.Handler)
	t.Cleanup(e.srv.Close)
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// claudeCodeBody 是 Claude Code 样子的请求体（合成的）。
func claudeCodeBody(model string, stream bool) string {
	s := "false"
	if stream {
		s = "true"
	}
	return `{"model":"` + model + `","max_tokens":32000,"stream":` + s + `,"system":[{"type":"text","text":"You are Claude Code, Anthropic's official CLI for Claude."}],` +
		`"messages":[{"role":"user","content":[{"type":"text","text":"你好"}]}],"metadata":{"user_id":"user_test"}}`
}

// post 发一个 Claude Code 样子的 /v1/messages 请求，会话是 sess-e2e-1，返回状态和回复体。
func (e *apiEnv) post(body string) (int, http.Header, string) {
	e.t.Helper()
	return e.postSession("sess-e2e-1", body)
}

// postSession 同 post，会话标识是 session（同一个会话粘在同一个号上）。
func (e *apiEnv) postSession(session, body string) (int, http.Header, string) {
	e.t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/messages?beta=true", strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", testKey)
	req.Header.Set("Anthropic-Version", "2023-06-01")
	req.Header.Set("Anthropic-Beta", "claude-code-20250219,interleaved-thinking-2025-05-14")
	req.Header.Set("User-Agent", "claude-cli/2.1.321 (external, cli)")
	req.Header.Set("X-Claude-Code-Session-Id", session)
	req.Header.Set("X-Stainless-Package-Version", "0.128.0")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(b)
}

// models 是假服务收到的模型请求（路径以 suffix 结尾）。
func (e *apiEnv) models(suffix string) []fakeapi.Recorded {
	var out []fakeapi.Recorded
	for _, r := range e.fa.Requests() {
		if strings.HasSuffix(strings.SplitN(r.Path, "?", 2)[0], suffix) && r.Method == http.MethodPost && !isProbe(r) {
			out = append(out, r)
		}
	}
	return out
}

// isProbe 报告上游收到的是额度探测（管理员手动发的，probe.go），不是客户端的请求。
func isProbe(r fakeapi.Recorded) bool {
	return strings.Contains(string(r.Body), `"max_tokens":1,"messages":[{"role":"user","content":"quota"}]`)
}

// probes 是上游收到的额度探测。
func (e *apiEnv) probes() []fakeapi.Recorded {
	var out []fakeapi.Recorded
	for _, r := range e.fa.Requests() {
		if isProbe(r) {
			out = append(out, r)
		}
	}
	return out
}

// 每个号最近一次额度探测的时刻：这个进程里没探测过时没有；客户端自己发来的额度探测、管理员手动发的都记，手动的结果里带上。
func TestProbeTimes(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`,
		errOpts, apiAccount{id: "cc01", auth: account.AuthOAuth})
	if _, ok := e.gw.LastProbe("cc01"); ok {
		t.Fatal("还没探测过")
	}
	if status, _, got := e.post(`{"model":"claude-opus-4-6","max_tokens":1,"messages":[{"role":"user","content":"quota"}],` +
		`"metadata":{"user_id":"{\"device_id\":\"d\",\"account_uuid\":\"a\",\"session_id\":\"sess-e2e-1\"}"}}`); status != 200 {
		t.Fatalf("%d %s", status, got)
	}
	var first time.Time
	for i := 0; i < 200; i++ { // 请求记录在回复写完后才交（核心的 record）
		if at, ok := e.gw.LastProbe("cc01"); ok {
			first = at
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if first.IsZero() {
		t.Fatal("客户端自己发来的额度探测要记下时刻")
	}
	res, err := e.gw.Probe(context.Background(), "cc01")
	at, ok := e.gw.LastProbe("cc01")
	if err != nil || !ok || at.Before(first) || res.LastProbeAt == nil || *res.LastProbeAt != at.UTC().Format(time.RFC3339) {
		t.Fatalf("手动探测以后：%v %v %+v %v", at, ok, res, err)
	}
}

// probeOK：状态 200，读到 5 小时 37%（重置时刻 1795530000）、7 天 22%（没给重置时刻）。
func probeOK(res admin.ProbeResult) bool {
	u := res.Usage
	return res.Status == 200 && res.Error == "" && len(u) == 2 && u[0].Minutes == 300 && u[0].UsedPercent == 37 &&
		u[0].ResetAt != nil && *u[0].ResetAt == "2026-11-24T14:20:00Z" && u[1].Minutes == 10080 && u[1].UsedPercent == 22 && u[1].ResetAt == nil
}

// 手动查额度（Gateway.Probe，管理接口 POST /api/accounts/{id}/probe 调它；v3-credits 起）：客户端请求不会自动触发；
// 手动查发 Claude Code 2.1.358 的 GET /api/oauth/usage?cedar_ember=1&skip_spend=1（不再发额度探测），回复里的 5 小时、7 天用量
// 回给管理员，重置卡记进数据库；api key 号不能查。
func TestAnthropicProbe(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`,
		errOpts, apiAccount{id: "cc01", auth: account.AuthOAuth}, apiAccount{id: "ak01", auth: account.AuthAPIKey})
	if status, _, got := e.postSession("sess-probe", claudeCodeBody("claude-opus-4-6", false)); status != 200 {
		t.Fatalf("%d %s", status, got)
	}
	if ps := e.probes(); len(ps) != 0 {
		t.Fatalf("客户端请求不该触发额度探测：%d 个", len(ps))
	}
	e.fa.Push(fakeapi.Reply{Status: 200, Body: `{"five_hour":{"utilization":37,"resets_at":"2026-11-24T14:20:00+00:00"},` +
		`"seven_day":{"utilization":22,"resets_at":null},"seven_day_opus":null,` +
		`"cedar_ember":{"eligible":true,"grants":[{"id":"grant_b","resets_left":1,"ends_at":"2026-12-10T00:00:00Z","clears":["seven_day"]},` +
		`{"id":"grant_a","resets_left":2,"ends_at":"2026-12-03T00:00:00Z","clears":["five_hour"]}],"next_grant_id":"grant_b"}}`})
	res, err := e.gw.Probe(context.Background(), "cc01")
	if err != nil || !probeOK(res) {
		t.Fatalf("查额度结果：%+v %v", res, err)
	}
	if ps := e.probes(); len(ps) != 0 {
		t.Fatalf("手动查额度不再发额度探测：%d 个", len(ps))
	}
	if q := usageQueries(e); len(q) != 1 || !usageQueryOK(q[0]) {
		t.Fatalf("查额度的请求：%+v", q)
	}
	c := waitCredits(t, e.gw, "cc01", func(c store.Credits) bool { return !c.CardsAt.IsZero() })
	if got := cardsText(c); got != "grant_b/1/anthropic,grant_a/2/anthropic 0" || c.HasBalance ||
		c.Cards[1].ExpiresAt.UTC().Format(time.RFC3339) != "2026-12-03T00:00:00Z" {
		t.Fatalf("存下的卡：%+v", c)
	}
	if _, err := e.gw.Probe(context.Background(), "ak01"); !errors.Is(err, admin.ErrProbeUnsupported) {
		t.Fatalf("api key 号：%v", err)
	}
}

// usageQueries 是上游收到的订阅号查额度请求（/api/oauth/usage）。
func usageQueries(e *apiEnv) []fakeapi.Recorded {
	var q []fakeapi.Recorded
	for _, r := range e.fa.Requests() {
		if strings.HasPrefix(r.Path, "/api/oauth/usage") {
			q = append(q, r)
		}
	}
	return q
}

// usageQueryOK 查订阅号查额度的请求照 Claude Code 2.1.358 程序：GET 带 cedar_ember，头没有 cca 多发的 x-app。
func usageQueryOK(r fakeapi.Recorded) bool {
	h := r.Header
	return r.Method == http.MethodGet && r.Path == "/api/oauth/usage?cedar_ember=1&skip_spend=1" &&
		h.Get("User-Agent") == "claude-cli/2.1.358 (external, cli)" && h.Get("Anthropic-Beta") == "oauth-2025-04-20" &&
		h.Get("Authorization") == "Bearer test-oauth-access-0" && h.Get("X-App") == ""
}

// apikey 号直接转发：流式和非流式，请求体逐字节原样到上游，回复逐字节原样回客户端；
// 鉴权头是 x-api-key，客户端的 key 不转；转换器照转客户端的 anthropic-beta。
func TestAnthropicAPIKeyDirect(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*"]}`, errOpts,
		apiAccount{id: "ak01", auth: account.AuthAPIKey})
	for _, stream := range []bool{true, false} {
		body := claudeCodeBody("claude-sonnet-4-5", stream)
		status, h, got := e.post(body)
		want := fakeapi.ClaudeMessage("msg_1", "claude-sonnet-4-5", "你好")
		if stream {
			want = fakeapi.ClaudeStream("msg_1", "claude-sonnet-4-5", "你好")
		}
		if status != 200 || got != want {
			t.Fatalf("stream=%v：%d %s", stream, status, got)
		}
		if stream != strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
			t.Errorf("stream=%v：Content-Type %s", stream, h.Get("Content-Type"))
		}
		reqs := e.models("/v1/messages")
		r := reqs[len(reqs)-1]
		if string(r.Body) != body {
			t.Errorf("stream=%v：上游收到的请求体和客户端发的不同：%s", stream, r.Body)
		}
		if r.Path != "/v1/messages?beta=true" || r.Header.Get("X-Api-Key") != "test-api-key" || r.Header.Get("Authorization") != "" {
			t.Errorf("stream=%v：地址或鉴权头不对：%s", stream, r.Path)
		}
		if b := r.Header.Get("Anthropic-Beta"); b != "claude-code-20250219,interleaved-thinking-2025-05-14" { // 原件照转
			t.Errorf("stream=%v：anthropic-beta %s", stream, b)
		}
	}
}

// oauth 号直接转发：Bearer、Claude Code 的头照转（第 2 步起照官方组装：客户端没发的头不补，例 x-app），anthropic-beta 带 oauth 值
// 和第一方的 beta（这个请求没有 thinking，按 Claude Code 的辅助请求补）；令牌过期时上游回 401，
// 错误表（errOpts）让它刷新后同一个号重发成功，新令牌写进数据库。
func TestAnthropicOAuthDirect(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`,
		errOpts, apiAccount{id: "cc01", auth: account.AuthOAuth})
	for _, stream := range []bool{true, false} {
		status, _, got := e.post(claudeCodeBody("claude-opus-4-6", stream))
		if status != 200 || !strings.Contains(got, "你好") {
			t.Fatalf("stream=%v：%d %s", stream, status, got)
		}
	}
	r := e.models("/v1/messages")[0]
	for k, want := range map[string]string{
		"Authorization": "Bearer test-oauth-access-0",
		"Anthropic-Beta": "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,prompt-caching-scope-2026-01-05,inline-tools-2026-09-15," +
			"advisor-tool-2026-03-01,mid-conversation-system-clear-at-2026-08-21,cache-diagnosis-2026-04-07", // 原件加 oauth 值、第一方的 beta
		"User-Agent":                  "claude-cli/2.1.321 (external, cli)",
		"X-App":                       "",
		"X-Claude-Code-Request-Class": "auxiliary",
	} {
		if got := r.Header.Get(k); got != want {
			t.Errorf("%s = %q，要 %q", k, got, want)
		}
	}
	if r.Header.Get("X-Api-Key") != "" {
		t.Error("oauth 号不该发 x-api-key（客户端的 key 也不能转）")
	}

	e.fa.Expire("test-oauth-access-0")
	status, _, got := e.post(claudeCodeBody("claude-opus-4-6", true))
	if status != 200 || !strings.Contains(got, "message_stop") || e.fa.Issued() != 1 {
		t.Fatalf("401 后应刷新重发：%d，换了 %d 次：%s", status, e.fa.Issued(), got)
	}
	reqs := e.models("/v1/messages")
	if last := reqs[len(reqs)-1]; last.Header.Get("Authorization") != "Bearer test-oauth-access-1" {
		t.Error("重发没用新令牌")
	}
	c, err := e.gw.Store.Credential(context.Background(), "cc01")
	if err != nil || c.AccessToken != "test-oauth-access-1" || c.RefreshToken != "test-oauth-refresh-1" {
		t.Errorf("新令牌没写进数据库：%v", err)
	}
}

// DeepSeek 的 Anthropic 地址（compatible，format: claude）：直接转发到 {base}/anthropic/v1/messages，鉴权头 x-api-key。
func TestDeepSeekAnthropicAddress(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}/anthropic", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "claude"})
	for _, stream := range []bool{true, false} {
		body := claudeCodeBody("deepseek-chat", stream)
		status, _, got := e.post(body)
		if status != 200 || !strings.Contains(got, "你好") {
			t.Fatalf("stream=%v：%d %s", stream, status, got)
		}
		reqs := e.models("/v1/messages")
		r := reqs[len(reqs)-1]
		if r.Path != "/anthropic/v1/messages" || r.Header.Get("X-Api-Key") != "test-api-key" || string(r.Body) != body {
			t.Errorf("stream=%v：地址 %s 或鉴权头、请求体不对", stream, r.Path)
		}
		if r.Header.Get("Anthropic-Beta") != "" {
			t.Errorf("compatible 上游不转客户端的 anthropic-beta")
		}
	}
}

// DeepSeek 的 Responses 地址（compatible，format: responses）：Claude Code 的请求经中间格式转成 Responses，
// 发到 {base}/responses，鉴权头 Authorization: Bearer；回复转回 claude 格式。
func TestDeepSeekResponsesAddress(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	for _, stream := range []bool{true, false} {
		status, _, got := e.post(claudeCodeBody("deepseek-chat", stream))
		if status != 200 || !strings.Contains(got, "你好") {
			t.Fatalf("stream=%v：%d %s", stream, status, got)
		}
		if stream != strings.Contains(got, "event: message_start") {
			t.Errorf("stream=%v：回复格式不对：%s", stream, got)
		}
	}
	reqs := e.models("/responses")
	if len(reqs) != 2 {
		t.Fatalf("上游收到 %d 个请求", len(reqs))
	}
	r := reqs[0]
	if r.Path != "/responses" || r.Header.Get("Authorization") != "Bearer test-api-key" || r.Header.Get("X-Api-Key") != "" {
		t.Errorf("地址 %s 或鉴权头不对", r.Path)
	}
	if !strings.Contains(string(r.Body), `"model":"deepseek-chat"`) || strings.Contains(string(r.Body), `"messages"`) {
		t.Errorf("请求体应是 Responses 格式：%s", r.Body)
	}
}

// CC → Responses（兼容地址）端到端：检查发给上游的完整 JSON 和头，锁住通用 Responses 协议字段。
func TestClaudeToResponsesGenericFields(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	body := `{"model":"deepseek-chat","max_tokens":32000,"stream":false,"temperature":0,` +
		`"system":[{"type":"text","text":"sys"}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],` +
		`"tools":[{"name":"f","description":"d","input_schema":{"$schema":"http://x","type":"object","properties":{"x":{"type":"string","uniqueItems":true}}}}],` +
		`"stop_sequences":["x"]}`
	status, _, got := e.post(body)
	if status != 200 || !strings.Contains(got, "你好") {
		t.Fatalf("%d %s", status, got)
	}
	reqs := e.models("/responses")
	if len(reqs) != 1 {
		t.Fatalf("上游收到 %d 个请求", len(reqs))
	}
	r := reqs[0]
	if r.Path != "/responses" || r.Header.Get("Authorization") != "Bearer test-api-key" || r.Header.Get("Accept") != "text/event-stream" {
		t.Errorf("地址或头不对：%s %v", r.Path, r.Header)
	}
	var obj map[string]any
	if err := json.Unmarshal(r.Body, &obj); err != nil {
		t.Fatalf("上游请求体不是 JSON：%v %s", err, r.Body)
	}
	if obj["stream"] != true || obj["store"] != false || obj["max_output_tokens"] != float64(32000) ||
		obj["temperature"] != float64(0) || obj["instructions"] != "sys" {
		t.Errorf("顶层字段：%#v", obj)
	}
	for _, k := range []string{"reasoning", "include", "parallel_tool_calls", "tool_choice", "stop"} {
		if _, ok := obj[k]; ok {
			t.Errorf("没给 %s 不该写：%#v", k, obj)
		}
	}
	tools, _ := obj["tools"].([]any)
	if len(tools) != 1 {
		t.Fatalf("工具：%#v", obj["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	if tool["name"] != "f" || tool["strict"] != false {
		t.Errorf("工具 strict：%#v", tool)
	}
	schema, _ := json.Marshal(tool["parameters"])
	if !strings.Contains(string(schema), `"$schema"`) || !strings.Contains(string(schema), `"uniqueItems"`) {
		t.Errorf("通用 Responses 不删合法约束：%s", schema)
	}
	if strings.Contains(string(r.Body), `"stop"`) {
		t.Errorf("不该发 stop：%s", r.Body)
	}
}

// CC 带 thinking 转通用 Responses：adaptive 写出 reasoning.effort 和 include；disabled 两者都不写。
func TestClaudeToResponsesThinkingFields(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	mk := func(thinking string) string {
		return `{"model":"deepseek-chat","max_tokens":4000,"stream":true,"system":[{"type":"text","text":"sys"}],` +
			`"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}],"thinking":` + thinking + `}`
	}
	if status, _, got := e.post(mk(`{"type":"adaptive"}`)); status != 200 {
		t.Fatalf("adaptive：%d %s", status, got)
	}
	if status, _, got := e.post(mk(`{"type":"disabled"}`)); status != 200 {
		t.Fatalf("disabled：%d %s", status, got)
	}
	reqs := e.models("/responses")
	if len(reqs) != 2 {
		t.Fatalf("上游收到 %d 个请求", len(reqs))
	}
	var adaptive, disabled map[string]any
	if err := json.Unmarshal(reqs[0].Body, &adaptive); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(reqs[1].Body, &disabled); err != nil {
		t.Fatal(err)
	}
	if rs, ok := adaptive["reasoning"].(map[string]any); !ok || rs["effort"] != "high" {
		t.Errorf("adaptive 应写 effort=high：%#v", adaptive["reasoning"])
	}
	if inc, ok := adaptive["include"].([]any); !ok || len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
		t.Errorf("adaptive 应写 include：%#v", adaptive["include"])
	}
	if _, ok := disabled["reasoning"]; ok {
		t.Errorf("disabled 不写 reasoning：%#v", disabled["reasoning"])
	}
	if _, ok := disabled["include"]; ok {
		t.Errorf("disabled 不写 include：%#v", disabled["include"])
	}
}

// 模型清单：插件 anthropic 拉清单时 oauth 号默认身份的 User-Agent 用转换器照的版本号（official.yaml 的 2.1.358）。
func TestAnthropicSync(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token"}`,
		errOpts, apiAccount{id: "cc01", auth: account.AuthOAuth})
	if _, err := e.gw.Catalog.Sync(context.Background(), pluginids.Anthropic); err != nil {
		t.Fatal(err)
	}
	if ms, _ := e.gw.Catalog.AccountModels(account.Account{ID: "cc01", Plugin: pluginids.Anthropic}); !slices.Contains(ms, "claude-opus-4-6") {
		t.Fatal("模型清单没拉到")
	}
	if status, _, got := e.post(claudeCodeBody("claude-opus-4-6", false)); status != 200 {
		t.Fatalf("%d %s", status, got)
	}
	// 拉模型清单没有客户端，用默认身份：版本号是转换器照的；发对话时 Claude Code 自己的 User-Agent 照转。
	for _, r := range e.fa.Requests() {
		if r.Method == http.MethodGet && strings.HasPrefix(r.Path, "/v1/models") && r.Header.Get("User-Agent") != "claude-cli/2.1.358 (external, cli)" {
			t.Errorf("拉清单的 User-Agent %q", r.Header.Get("User-Agent"))
		}
	}
	if ua := e.models("/v1/messages")[0].Header.Get("User-Agent"); ua != "claude-cli/2.1.321 (external, cli)" {
		t.Errorf("发对话的 User-Agent 应是客户端的：%q", ua)
	}

}

// 兼容接口的号也拉模型清单。
func TestCompatibleSync(t *testing.T) {
	ds := newAPIEnv(t, `deepseek: {base_url: "{base}"}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	if _, err := ds.gw.Catalog.Sync(context.Background(), pluginids.DeepSeek); err != nil {
		t.Fatal(err)
	}
	if ms, _ := ds.gw.Catalog.AccountModels(account.Account{ID: "ds01", Plugin: pluginids.DeepSeek}); !slices.Contains(ms, "claude-haiku-4-5") {
		t.Error("compatible 的模型清单没拉到")
	}
}

// oauth 号和 apikey 号用同一个插件：两个号都挑得到，各自的鉴权头和 anthropic-beta 都对。
// 同一个会话粘在同一个号上，所以换着会话发，直到两种号都用过（最多 16 个会话）。
func TestAnthropicMixedAccounts(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`, errOpts,
		apiAccount{id: "ak01", auth: account.AuthAPIKey}, apiAccount{id: "cc01", auth: account.AuthOAuth})
	seen := map[string]string{}
	for i := 0; i < 16 && len(seen) < 2; i++ {
		sess := fmt.Sprintf("sess-mix-%d", i)
		if status, _, got := e.postSession(sess, claudeCodeBody("claude-opus-4-6", false)); status != 200 {
			t.Fatalf("%d %s", status, got)
		}
		reqs := e.models("/v1/messages")
		r := reqs[len(reqs)-1]
		if r.Header.Get("X-Claude-Code-Session-Id") != sess || r.Header.Get("X-Stainless-Package-Version") != "0.128.0" {
			t.Errorf("Claude Code 的头没照转：%v", r.Header)
		}
		if r.Header.Get("X-Api-Key") != "" {
			seen["apikey"] = r.Header.Get("Anthropic-Beta")
		} else {
			seen["oauth"] = r.Header.Get("Anthropic-Beta")
		}
	}
	if seen["apikey"] != "claude-code-20250219,interleaved-thinking-2025-05-14" ||
		seen["oauth"] != "claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14,prompt-caching-scope-2026-01-05,inline-tools-2026-09-15,advisor-tool-2026-03-01,"+
			"mid-conversation-system-clear-at-2026-08-21,cache-diagnosis-2026-04-07" {
		t.Fatalf("两种号的 anthropic-beta 不对：%v", seen)
	}
}
