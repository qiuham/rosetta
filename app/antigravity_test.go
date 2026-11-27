package app_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/app"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeag"
	"rosetta/testsupport/pluginids"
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
	e := &agEnv{fa: fakeag.New(t)}
	w := &env{t: t, dir: t.TempDir()}
	w.write("resources/agy/1.5.18/prompt.json", fakeag.Prompt) // 合成的官方原文（第 1 层默认的资源名）
	w.write("rosetta.yaml", "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n"+
		"  google: {models: [\"gemini-*\"], base_url: \""+e.fa.URL+"\", token_url: \""+e.fa.URL+"/token\", "+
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
	must(t, st.AddAccount(ctx, store.Account{ID: "ag01", Plugin: "google", Auth: account.AuthOAuth, Enabled: true}, c))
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
