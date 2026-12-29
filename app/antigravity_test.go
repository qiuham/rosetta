package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/app"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeag"
)

// 经 app 组装的端到端测试：Claude Code 格式和 OpenAI 格式的请求经中间格式发给假 Antigravity（google 执行器）。
// 令牌全是假值。

type agEnv struct {
	fa  *fakeag.Server
	srv *httptest.Server
	gw  *app.Gateway
}

// newAGEnv 建环境：一个上游 ag（google 执行器，指向假服务），一个号 ag01（令牌 test-ag-access-0，项目编号 project，
// 空串表示第一次用时开通）。
func newAGEnv(t *testing.T, project string) *agEnv {
	t.Helper()
	return newAGEnvGoogle(t, project, `models: ["gemini-*"], model_map: {"gemini-4-neon": "gemini-4-neon-high"}`)
}

// newAGEnvGoogle 同 newAGEnv，google 平台的设置（models、model_map 等）由 google 给（写在 base_url、token_url 前面）。
func newAGEnvGoogle(t *testing.T, project, google string) *agEnv {
	t.Helper()
	e := &agEnv{fa: fakeag.New(t)}
	w := &env{t: t, dir: t.TempDir()}
	w.write("resources/agy/1.5.18/prompt.json", fakeag.Prompt) // 合成的官方原文（第 1 层默认的资源名）
	w.write("rosetta.yaml", "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplatforms:\n"+
		"  google: {"+google+", base_url: \""+e.fa.URL+"\", token_url: \""+e.fa.URL+"/token\", "+
		// 上游回 401 时凭据算失效，刷新后同一个号再发一次（以前的 ag.401 规则，plan-antigravity.md 5.2）
		"errors: [{status: 401, signal: credential_invalid}]}\n"+
		"limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}\n")
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(w.dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	must(t, st.AddUser(ctx, store.User{Name: "tester", Enabled: true}))
	must(t, st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte(testKey)), User: "tester"}))
	c := store.Credential{AccessToken: "test-ag-access-0", RefreshToken: "test-ag-refresh-0", ExpiresAt: time.Now().Add(time.Hour),
		ProjectID: project, State: store.StateOK}
	e.fa.AddToken(c.AccessToken, c.RefreshToken)
	must(t, st.AddAccount(ctx, store.Account{ID: "ag01", Platform: "google", Auth: account.AuthOAuth, Enabled: true}, c))
	_ = st.Close()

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

// chats 是假服务收到的对话请求体。
func (e *agEnv) chats(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, r := range e.fa.Calls("streamGenerateContent") {
		var m map[string]any
		if err := json.Unmarshal(r.Body, &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

// TestAntigravityToolRound：Claude Code → Antigravity。第一次用时开通项目；上游回思考、文字、工具调用（都带签名），
// 客户端收到 claude 格式，思考和工具调用的签名是 rs1.antigravity. 包（文字上的丢掉）；第 2 轮带回，上游收到原样的 thoughtSignature。
func TestAntigravityToolRound(t *testing.T) {
	e := newAGEnv(t, "")
	e.fa.Push(fakeag.ThinkCall("要读文件", "我读一下", "call_1", "Read", `{"file_path":"/a"}`))
	tools := `,"tools":[{"name":"Read","input_schema":{"type":"object","properties":{"file_path":{"type":"string"}}}}]`
	first := strings.Replace(claudeCodeBody("gemini-4-neon-high", true), `,"messages"`, tools+`,"messages"`, 1)
	res := (&env{t: t, srv: e.srv}).post(context.Background(), first)
	blocks, stop := assemble(t, sseEvents(t, res.Body))
	if res.StatusCode != 200 || stop != "tool_use" || len(blocks) != 4 {
		t.Fatalf("第 1 轮 %d %s：%s", res.StatusCode, stop, mustJSON(t, blocks))
	}
	for _, i := range []int{0, 3} { // 回答文字上的签名丢掉，不补块
		if blocks[i]["type"] != "thinking" || !strings.HasPrefix(str(blocks[i]["signature"]), "rs1.antigravity.") {
			t.Fatalf("第 %d 块应该带 rs1 签名：%v", i, blocks[i])
		}
	}
	checkAGRequest(t, e)

	var m map[string]any
	must(t, json.Unmarshal([]byte(first), &m))
	m["messages"] = append(m["messages"].([]any), map[string]any{"role": "assistant", "content": blocks},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "内容"}}})
	res = (&env{t: t, srv: e.srv}).post(context.Background(), mustJSON(t, m))
	if blocks, _ := assemble(t, sseEvents(t, res.Body)); len(blocks) != 1 || blocks[0]["text"] != "你好" {
		t.Fatalf("第 2 轮：%s", mustJSON(t, blocks))
	}
	body := string(e.fa.Calls("streamGenerateContent")[1].Body)
	for _, sig := range []string{`"thoughtSignature":"sig-think"`, `"thoughtSignature":"sig-call"`} {
		if !strings.Contains(body, sig) {
			t.Errorf("第 2 轮上游请求里没有 %s", sig)
		}
	}
	if n := len(e.fa.Calls("loadCodeAssist")); n != 1 {
		t.Errorf("开通了 %d 次", n)
	}
}

// checkAGRequest 查第 1 个对话请求：外层的 project、requestId、model，请求头的令牌和 User-Agent。
func checkAGRequest(t *testing.T, e *agEnv) {
	t.Helper()
	up := e.chats(t)[0]
	if mustJSON(t, []any{up["project"], up["model"]}) != `["proj-onboarded","gemini-4-neon-high"]` || !strings.HasPrefix(str(up["requestId"]), "agent/") {
		t.Fatalf("上游收到：%v %v %v", up["project"], up["requestId"], up["model"])
	}
	call := e.fa.Calls("streamGenerateContent")[0]
	if call.Header.Get("Authorization") != "Bearer test-ag-access-0" || !strings.HasPrefix(call.Header.Get("User-Agent"), "antigravity/cli/1.5.18 ") {
		t.Fatalf("请求头：%v", call.Header)
	}
}

// TestAntigravityResponsesEntry：OpenAI 入口 → Antigravity，非流式；上游回 401 时刷新令牌、同一个号再发一次。
func TestAntigravityResponsesEntry(t *testing.T) {
	e := newAGEnv(t, "proj-abc123")
	e.fa.Expire("test-ag-access-0")
	status, _, body := postResponses(t, e.srv.URL, piBody("gemini-4-neon-high", false))
	var resp struct {
		Status string `json:"status"`
		Output []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || status != 200 || resp.Status != "completed" || resp.Output[0].Content[0].Text != "你好" {
		t.Fatalf("%d %v：%s", status, err, body)
	}
	calls := e.fa.Calls("streamGenerateContent")
	if e.fa.Issued() != 1 || calls[len(calls)-1].Header.Get("Authorization") != "Bearer test-ag-access-1" {
		t.Fatalf("刷新 %d 次，最后一次的令牌换了吗：%v", e.fa.Issued(), calls[len(calls)-1].Header.Get("Authorization") == "Bearer test-ag-access-1")
	}
	// 照官方 agy：systemInstruction 是 agy 的原文（这里是合成的），客户端的系统提示挪进第一条用户消息开头。
	req := e.chats(t)[len(calls)-1]["request"].(map[string]any)
	first := mustJSON(t, req["contents"].([]any)[0])
	if !strings.Contains(first, "你是写代码的助手。") || !strings.Contains(first, "项目在 /work。") ||
		!strings.Contains(mustJSON(t, req["systemInstruction"]), "synthetic agy system") {
		t.Fatalf("系统提示：%s", first)
	}
}

// TestAntigravityAgyGateway：agy 1.6.4 企业网关（wireProtocol=openai）发的 Chat 请求 → Antigravity。
// 模型名和思考档位是拆开的（gemini-4-neon + reasoning_effort=low），按模型目录合回 gemini-4-neon-low；
// 系统的 content 是 [{text:…}]（不带 type），不挡住请求；流式回复是 Chat 的 [DONE]。
func TestAntigravityAgyGateway(t *testing.T) {
	e := newAGEnv(t, "proj-1")
	e.fa.Push(fakeag.Text("你好"))
	body := `{"max_completion_tokens":65536,"messages":[` +
		`{"role":"system","content":[{"text":"agy 自己的系统提示"}]},` +
		`{"role":"user","content":"<USER_REQUEST>\nhi\n</USER_REQUEST>"}],` +
		`"model":"gemini-4-neon","reasoning_effort":"low","stream":true,"stream_options":{"include_usage":true},` +
		`"tools":[{"type":"function","function":{"name":"read_file","description":"读文件","parameters":{"type":"object","properties":{"path":{"type":"string"}}}}}]}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.srv.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("User-Agent", "antigravity/cli/1.5.18 (aidev_client; os_type=linux; arch=amd64; cl=1051926885; auth_method=gateway)")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || !strings.Contains(string(out), `"content":"你好"`) || !strings.HasSuffix(string(out), "data: [DONE]\n\n") {
		t.Fatalf("回复 %d：%s", res.StatusCode, out)
	}
	up := e.chats(t)[0]
	if up["model"] != "gemini-4-neon-low" || !strings.Contains(string(e.fa.Calls("streamGenerateContent")[0].Body), `"thinkingLevel":"LOW"`) {
		t.Fatalf("上游模型或思考档位：%v", up["model"])
	}
	inner := up["request"].(map[string]any)
	first := mustJSON(t, inner["contents"].([]any)[0])
	if !strings.Contains(first, "agy 自己的系统提示") || !strings.Contains(first, "CLIENT_SYSTEM_PROMPT") ||
		!strings.Contains(mustJSON(t, inner["systemInstruction"]), "synthetic agy system") {
		t.Fatalf("系统提示：%s", first)
	}
	tools := inner["tools"].([]any)[0].(map[string]any)["functionDeclarations"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["name"] != "read_file" {
		t.Fatalf("工具：%v", tools)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		rs, err := e.gw.Store.Requests(context.Background(), store.RequestQuery{Limit: 10})
		if err == nil && len(rs) == 1 {
			if rs[0].Harness != "antigravity_cli" || rs[0].Model != "gemini-4-neon-low" {
				t.Fatalf("请求记录：%q %q，要 agy gemini-4-neon-low", rs[0].Harness, rs[0].Model)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等了 5 秒没有请求记录")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// agy 网关的 base 模型名在默认配置（没写 models 白名单、没写 model_map）也能路由：号的清单里只有带档位的全名
// （gemini-4-neon-high/low），路由按清单拆出的 base 名接住请求，转换器再按 reasoning_effort 合成全名。
func TestAntigravityAgyGatewayDefaultRouting(t *testing.T) {
	e := newAGEnvGoogle(t, "proj-1", "client_version: 1.5.18")
	e.fa.Push(fakeag.Text("你好"))
	if _, err := e.gw.Catalog.Sync(context.Background(), "google"); err != nil {
		t.Fatal(err)
	}
	if status, out := agyPost(t, e.srv.URL, "gemini-4-neon", "low"); status != 200 {
		t.Fatalf("状态 %d：%s", status, out)
	}
	if got := e.chats(t)[0]["model"]; got != "gemini-4-neon-low" {
		t.Fatalf("上游模型 %v", got)
	}
	// 目录里没有的档位（minimal）：按号接的最高档回落，不发号没有的 base 名。
	e.fa.Push(fakeag.Text("你好"))
	if status, out := agyPost(t, e.srv.URL, "gemini-4-neon", "minimal"); status != 200 {
		t.Fatalf("不支持的档位状态 %d：%s", status, out)
	}
	if got := e.chats(t)[1]["model"]; got != "gemini-4-neon-high" {
		t.Fatalf("不支持的档位上游模型 %v", got)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		rs, err := e.gw.Store.Requests(context.Background(), store.RequestQuery{Limit: 10})
		if err == nil && len(rs) == 2 {
			if rs[0].Model != "gemini-4-neon-high" || rs[1].Model != "gemini-4-neon-low" {
				t.Fatalf("请求记录的模型：%q %q", rs[0].Model, rs[1].Model)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("等了 5 秒没有请求记录")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// 多账号档位不一致：A 只有 low、B 只有 high，agy 请求 high 要路由到 B（不能先选 A 再静默降档）。
func TestAntigravityAgyGatewayEffortPicksSupportingAccount(t *testing.T) {
	e := newAGEnvGoogle(t, "proj-1", "client_version: 1.5.18")
	ctx := context.Background()
	lowOnly := `models: ["gemini-4-neon-low"]`
	must(t, e.gw.Store.UpdateAccount(ctx, "ag01", store.AccountChange{Options: &lowOnly}))
	c2 := store.Credential{AccessToken: "test-ag-access-2", RefreshToken: "test-ag-refresh-2", ExpiresAt: time.Now().Add(time.Hour),
		ProjectID: "proj-1", State: store.StateOK}
	e.fa.AddToken(c2.AccessToken, c2.RefreshToken)
	must(t, e.gw.Store.AddAccount(ctx, store.Account{ID: "ag02", Platform: "google", Auth: account.AuthOAuth,
		Options: `models: ["gemini-4-neon-high"]`, Enabled: true}, c2))
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	p, err := e.gw.SimulateRouting(ctx, admin.RoutingInput{Model: "gemini-4-neon", Client: "antigravity_cli", Effort: "high"})
	if err != nil || p.Next != "ag02" || p.RouteKey != "gemini-4-neon-high" {
		t.Fatalf("模拟：%+v %v", p, err)
	}
	e.fa.Push(fakeag.Text("你好"), fakeag.Text("你好"))
	if status, out := agyPost(t, e.srv.URL, "gemini-4-neon", "high"); status != 200 {
		t.Fatalf("high 状态 %d：%s", status, out)
	}
	if got := e.chats(t)[0]["model"]; got != "gemini-4-neon-high" {
		t.Fatalf("high 上游模型 %v", got)
	}
	if auth := e.fa.Calls("streamGenerateContent")[0].Header.Get("Authorization"); auth != "Bearer test-ag-access-2" {
		t.Fatalf("high 应该走支持 high 的 ag02：%q", auth)
	}
	if status, out := agyPost(t, e.srv.URL, "gemini-4-neon", "low"); status != 200 {
		t.Fatalf("low 状态 %d：%s", status, out)
	}
	if got := e.chats(t)[1]["model"]; got != "gemini-4-neon-low" {
		t.Fatalf("low 上游模型 %v", got)
	}
	if auth := e.fa.Calls("streamGenerateContent")[1].Header.Get("Authorization"); auth != "Bearer test-ag-access-0" {
		t.Fatalf("low 应该走支持 low 的 ag01：%q", auth)
	}
}

// TestAntigravityEntryOwnsClient：接入客户端由路径决定，不按 User-Agent 猜测。
func TestAntigravityEntryOwnsClient(t *testing.T) {
	e := newAGEnv(t, "proj-1")
	e.fa.Push(fakeag.Text("你好"))
	body := `{"model":"gemini-4-neon","reasoning_effort":"low","messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.srv.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("User-Agent", "cursor/1.0")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("状态 %d", res.StatusCode)
	}
	if got := e.chats(t)[0]["model"]; got != "gemini-4-neon-low" {
		t.Fatalf("应使用入口客户端的档位：%v", got)
	}
}

// agyPost 发一个 agy 网关样子的 Chat 请求（给模型、档位；空串表示不写 reasoning_effort）。
func agyPost(t *testing.T, url, model, effort string) (int, string) {
	t.Helper()
	eff := ""
	if effort != "" {
		eff = `,"reasoning_effort":"` + effort + `"`
	}
	body := `{"model":"` + model + `"` + eff + `,"stream":true,"stream_options":{"include_usage":true},` +
		`"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("User-Agent", "antigravity/cli/1.5.18 (aidev_client; os_type=linux; arch=amd64; cl=1051926885; auth_method=gateway)")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(out)
}

// TestAntigravityAgyGatewayEfforts：没有 models 白名单，靠号的模型清单 + model_map 的 base 别名路由；
// high、medium、low、xhigh、不带档位、已经是完整模型名时发上游的模型名。
func TestAntigravityAgyGatewayEfforts(t *testing.T) {
	e := newAGEnvGoogle(t, "proj-1", `model_map: {"gemini-4-neon": "gemini-4-neon-high"}`)
	e.fa.SetModels("gemini-4-neon-high", "gemini-4-neon-medium", "gemini-4-neon-low", "gemini-4-neon-xhigh")
	if _, err := e.gw.Catalog.Sync(context.Background(), "google"); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ model, effort, want string }{
		{"gemini-4-neon", "high", "gemini-4-neon-high"},
		{"gemini-4-neon", "medium", "gemini-4-neon-medium"},
		{"gemini-4-neon", "low", "gemini-4-neon-low"},
		{"gemini-4-neon", "xhigh", "gemini-4-neon-xhigh"},
		{"gemini-4-neon", "", "gemini-4-neon-high"},
		{"gemini-4-neon-high", "low", "gemini-4-neon-high"}, // 已经是完整名：不二次拼接
	} {
		e.fa.Push(fakeag.Text("你好"))
		n := len(e.chats(t))
		if status, body := agyPost(t, e.srv.URL, c.model, c.effort); status != 200 {
			t.Fatalf("%s + %s：%d %s", c.model, c.effort, status, body)
		}
		if got := e.chats(t)[n]["model"]; got != c.want {
			t.Errorf("%s + %s：上游模型 %v，要 %s", c.model, c.effort, got, c.want)
		}
	}
}

// TestAntigravityAgyGatewayUnsupportedEffort：号只有 high 这一个档位时，低档位回落到映射到的 high，不发号没有的模型。
func TestAntigravityAgyGatewayUnsupportedEffort(t *testing.T) {
	e := newAGEnvGoogle(t, "proj-1", `model_map: {"gemini-4-neon": "gemini-4-neon-high"}`)
	e.fa.SetModels("gemini-4-neon-high")
	if _, err := e.gw.Catalog.Sync(context.Background(), "google"); err != nil {
		t.Fatal(err)
	}
	e.fa.Push(fakeag.Text("你好"))
	if status, body := agyPost(t, e.srv.URL, "gemini-4-neon", "low"); status != 200 {
		t.Fatalf("%d %s", status, body)
	}
	if got := e.chats(t)[0]["model"]; got != "gemini-4-neon-high" {
		t.Fatalf("号只有 high 时发：%v", got)
	}
}

// TestAntigravityClaudeCodeEffortMap：Claude Code 带 output_config.effort（即使关掉思考）和精确 model_map 时，
// 按映射发模型，不会被 agy 网关的档位合名改掉。
func TestAntigravityClaudeCodeEffortMap(t *testing.T) {
	e := newAGEnvGoogle(t, "proj-1", `models: ["gemini-*"], model_map: {"claude-opus-5-5": "gemini-4-neon-high"}`)
	e.fa.Push(fakeag.Text("你好"))
	body := `{"model":"claude-opus-5-5","max_tokens":100,"thinking":{"type":"disabled"},"output_config":{"effort":"low"},` +
		`"messages":[{"role":"user","content":"你好"}]}`
	res := (&env{t: t, srv: e.srv}).post(context.Background(), body)
	if res.StatusCode != 200 {
		t.Fatalf("状态 %d", res.StatusCode)
	}
	_ = res.Body.Close()
	if got := e.chats(t)[0]["model"]; got != "gemini-4-neon-high" {
		t.Fatalf("Claude Code 的模型：%v", got)
	}
}

// 同一个原名，ag01 映射到别的模型，只有 ag02 能做该档位展开。不能把 ag02 的键套给 ag01。
func TestAntigravityExpansionStaysWithOwner(t *testing.T) {
	e := newAGEnvGoogle(t, "proj-1", `models: ["gemini-*"]`)
	ctx := context.Background()
	opts := `model_map: {gemini-4-neon: gemini-4-carbon-high}`
	must(t, e.gw.Store.UpdateAccount(ctx, "ag01", store.AccountChange{Options: &opts}))
	must(t, e.gw.Store.AddAccount(ctx, store.Account{ID: "ag02", Platform: "google", Auth: account.AuthOAuth, Enabled: true}, store.Credential{State: store.StateOK}))
	in := admin.RoutingInput{Client: "antigravity_cli", Model: "gemini-4-neon", Effort: "high"}
	p, err := e.gw.SimulateRouting(ctx, in)
	if err != nil || p.Next != "ag02" || p.RouteKey != "gemini-4-neon-high" || len(p.Candidates) != 2 || p.Candidates[0].Available {
		t.Fatalf("不应绕过 ag01 映射：%+v %v", p, err)
	}
	rule := &store.RoutingRule{Pattern: in.Model, Enabled: true, Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{{Type: "account", TargetID: "ag01"}}}}}
	must(t, e.gw.Store.SaveRoutingRule(ctx, rule))
	p, err = e.gw.SimulateRouting(ctx, in)
	if err != nil || p.Next != "ag01" || p.RouteKey != in.Model || len(p.Candidates) != 1 || p.Candidates[0].UpstreamModel != "gemini-4-carbon-high" {
		t.Fatalf("应按规则内映射：%+v %v", p, err)
	}
}

func TestAntigravityBaseModelsRespectPlan(t *testing.T) {
	e := newAGEnvGoogle(t, "proj-1", `models: [gemini-4-neon-high, gemini-4-neon-low]`)
	hasBase := func(h map[string]string) bool {
		t.Helper()
		code, body := getModels(t, e.srv.URL, h)
		if code != 200 {
			t.Fatalf("%d %s", code, body)
		}
		return strings.Contains(body, `"id":"gemini-4-neon"`)
	}
	if !hasBase(nil) || hasBase(map[string]string{"Originator": "codex_cli_rs"}) {
		t.Fatal("只应为支持展开的客户端列出原名")
	}
	rule := &store.RoutingRule{Pattern: "gemini-4-neon", Enabled: true, Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{{Type: "platform", TargetID: "openai"}}}}}
	must(t, e.gw.Store.SaveRoutingRule(context.Background(), rule))
	if hasBase(nil) {
		t.Fatal("原名被规则排除，不能列出")
	}
}
