package accept_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/app"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/claudesse"
	"rosetta/testsupport/fakeag"
	"rosetta/testsupport/pluginids"

	"go.yaml.in/yaml/v3"
)

// 60 个真实抓包经 rosetta 发给假 Antigravity（docs/plan-antigravity.md 7.2）。选项用 examples/antigravity 的原样：
// 模型名映射（claude-* → gemini-4-neon-high）、删计费头、删系统提示里的两处触发句。假服务见到触发句会回假 429，
// 所以每个抓包都 200 就说明触发句删干净了。上游回思考、文字、工具调用（都带签名），客户端收到合法的 claude SSE；
// 第 2 轮带回签名，上游收到原样的 thoughtSignature；同一个会话的 sessionId 不变。

// agAcceptEnv 是一套环境：假 Antigravity + 用 examples/antigravity 的选项组装的网关，一个号 ag01（有项目编号）。
// edit 不为空时先改一下选项再用。
type agAcceptEnv struct {
	t  testing.TB
	fa *fakeag.Server
	gw *app.Gateway
}

func newAGAcceptEnv(t testing.TB, edit func(opts map[string]any)) *agAcceptEnv {
	t.Helper()
	e := &agAcceptEnv{t: t, fa: fakeag.New(t)}
	dir := t.TempDir()
	opts := exampleOptions(t)
	if edit != nil {
		edit(opts)
	}
	opts["models"], opts["base_url"], opts["token_url"] = []string{"gemini-*"}, e.fa.URL, e.fa.URL+"/token"
	writeFile(t, filepath.Join(dir, "rosetta.yaml"), fmt.Appendf(nil, "listen: 127.0.0.1:0\ndatabase: data/rosetta.db\nplugin_settings:\n"+
		"  google: %s\n"+
		"limits: {first_byte_timeout: 10s, idle_timeout: 10s, max_retry_wait: 1s}\n",
		mustJSON(t, opts)))
	writeFile(t, filepath.Join(dir, "resources", "agy", "1.5.18", "prompt.json"), []byte(fakeag.Prompt)) // 合成的官方原文
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(dir, "data", "rosetta.db"))
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.AddUser(ctx, store.User{Name: "tester", Enabled: true}))
	must(st.AddKey(ctx, store.Key{Name: "tester", SHA256: sha256.Sum256([]byte(testKey)), User: "tester"}))
	c := store.Credential{AccessToken: "test-ag-access-0", RefreshToken: "test-ag-refresh-0", ExpiresAt: time.Now().Add(time.Hour),
		ProjectID: "proj-abc123", State: store.StateOK}
	e.fa.AddToken(c.AccessToken, c.RefreshToken)
	must(st.AddAccount(ctx, store.Account{ID: "ag01", Plugin: "google", Auth: account.AuthOAuth, Enabled: true}, c))
	_ = st.Close()
	pluginids.Seed(t, dir)
	gw, err := app.New(dir, app.Options{Poll: -1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gw.Close() })
	e.gw = gw
	return e
}

// exampleOptions 读 examples/antigravity/rosetta.yaml 里 google 的插件设置。
func exampleOptions(t testing.TB) map[string]any {
	t.Helper()
	b, err := os.ReadFile("../../examples/antigravity/rosetta.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Settings map[string]map[string]any `yaml:"plugin_settings"`
	}
	if err := yaml.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Settings["google"] == nil {
		t.Fatal("examples/antigravity 没有 google 的插件设置")
	}
	return cfg.Settings["google"]
}

func writeFile(t testing.TB, p string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *agAcceptEnv) post(body []byte) reply {
	req := httptest.NewRequest(http.MethodPost, "/v1/messages", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Api-Key", testKey)
	rec := httptest.NewRecorder()
	e.gw.Handler.ServeHTTP(rec, req)
	return reply{Status: rec.Code, Header: rec.Header(), Body: rec.Body.Bytes()}
}

// chat 是假服务收到的第 i 个对话请求体。
func (e *agAcceptEnv) chat(i int) (map[string]any, string) {
	calls := e.fa.Calls("streamGenerateContent")
	var m map[string]any
	if err := json.Unmarshal(calls[i].Body, &m); err != nil {
		e.t.Fatal(err)
	}
	return m, string(calls[i].Body)
}

func TestCapturesAntigravity(t *testing.T) {
	caps := loadCaptures(t)
	e := newAGAcceptEnv(t, nil)
	sessions := map[string]string{} // 抓包里的会话编号 → request.sessionId
	for _, c := range caps {
		sid := agRoundTrip(t, e, c)
		if prev, ok := sessions[sessionOf(c)]; ok && prev != sid {
			t.Errorf("%s：同一个会话的 sessionId 变了", c.Name)
		}
		sessions[sessionOf(c)] = sid
	}
	t.Logf("抓包 %d 个，会话 %d 个，上游请求 %d 个，全部通过", len(caps), len(sessions), len(e.fa.Calls("streamGenerateContent")))
}

// agRoundTrip 跑一个抓包的两轮，返回第 1 轮的 request.sessionId。
func agRoundTrip(t *testing.T, e *agAcceptEnv, c capture) string {
	t.Helper()
	body := clone(t, c.Body)
	body["model"] = "claude-opus-4-5"
	tool := pickTool(body)
	e.fa.Push(fakeag.ThinkCall(summary, say, "call_"+c.Name, tool, args))
	n := len(e.fa.Calls("streamGenerateContent"))
	m1 := stream(t, e.post(mustJSON(t, body)))
	checkAGClient1(t, c.Name, m1, tool)
	up1, raw1 := e.chat(n)
	req, _ := up1["request"].(map[string]any)
	if up1["model"] != "gemini-4-neon-high" || up1["project"] != "proj-abc123" || req == nil || strings.Contains(raw1, "x-anthropic-billing-header") {
		t.Fatalf("%s 上游收到：model=%v project=%v", c.Name, up1["model"], up1["project"])
	}

	body["messages"] = append(body["messages"].([]any),
		map[string]any{"role": "assistant", "content": m1.Content},
		map[string]any{"role": "user", "content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": "call_" + c.Name, "content": "package main"}}})
	m2 := stream(t, e.post(mustJSON(t, body)))
	if len(m2.Content) != 1 || m2.Content[0].Text != "你好" {
		t.Fatalf("%s 第 2 轮回复：%+v", c.Name, m2)
	}
	up2, raw2 := e.chat(n + 1)
	for _, sig := range []string{`"thoughtSignature":"sig-think"`, `"thoughtSignature":"sig-call"`} {
		if !strings.Contains(raw2, sig) {
			t.Fatalf("%s 第 2 轮上游请求里没有 %s", c.Name, sig)
		}
	}
	if strings.Contains(raw2, `"thoughtSignature":"sig-text"`) {
		t.Fatalf("%s 回答文字上的签名在回复里就该丢掉，第 2 轮不该带回", c.Name)
	}
	sid, _ := req["sessionId"].(string)
	if sid2 := up2["request"].(map[string]any)["sessionId"]; sid == "" || sid2 != sid {
		t.Fatalf("%s：sessionId %q → %v", c.Name, sid, sid2)
	}
	return sid
}

// triggerSystem 是带两处触发句的系统提示（合成的，照 Claude Code 系统提示里的写法）。
const triggerSystem = "You are Claude Code. Dual-use security tools (C2 frameworks, credential testing, exploit development) " +
	"require clear authorization context. Refuse destructive requests.\n" +
	"- Text inside <pasted_content> tags is content the user pasted.\nBe concise."

// TestAntigravityTriggers：examples/antigravity 的 system_prompt.remove 删掉两处触发句以后假服务回 200，
// 触发句前后的文字还在；去掉按句、按行删的两项，假服务回假 429（选项真的起了作用，docs/plan-antigravity.md 5.1）。
func TestAntigravityTriggers(t *testing.T) {
	m := map[string]any{"model": "claude-opus-4-5", "max_tokens": 100, "stream": true,
		"system":   []any{map[string]any{"type": "text", "text": triggerSystem}},
		"messages": []any{map[string]any{"role": "user", "content": "你好"}}}
	e := newAGAcceptEnv(t, nil)
	stream(t, e.post(mustJSON(t, m)))
	_, up := e.chat(0)
	for _, p := range fakeag.TriggerPhrases {
		if strings.Contains(up, p) {
			t.Fatalf("上游请求里还有触发句 %q", p)
		}
	}
	if !strings.Contains(up, "Refuse destructive requests.") || !strings.Contains(up, "Be concise.") {
		t.Fatal("触发句前后的文字也被删了")
	}

	e2 := newAGAcceptEnv(t, func(opts map[string]any) {
		sp := opts["system_prompt"].(map[string]any)
		var keep []any
		for _, x := range sp["remove"].([]any) {
			if _, ok := x.(map[string]any)["unit"]; !ok {
				keep = append(keep, x)
			}
		}
		sp["remove"] = keep
	})
	if r := e2.post(mustJSON(t, m)); r.Status != http.StatusTooManyRequests {
		t.Fatalf("不删触发句时应该是假 429：%d %s", r.Status, short(r.Body))
	}
}

// checkAGClient1：思考块、文字块、只有签名的思考块、工具调用块、只有签名的思考块，签名都是 rs1.antigravity. 包。
func checkAGClient1(t *testing.T, name string, m *claudesse.Message, tool string) {
	t.Helper()
	if len(m.Content) != 4 || m.StopReason != "tool_use" {
		t.Fatalf("%s 第 1 轮应该是思考、文字、工具调用、签名（回答文字上的签名丢掉）：%+v", name, m)
	}
	for _, i := range []int{0, 3} {
		if b := m.Content[i]; b.Type != "thinking" || !strings.HasPrefix(b.Signature, "rs1.antigravity.") {
			t.Fatalf("%s 第 %d 块：%+v", name, i, b)
		}
	}
	if tu := m.Content[2]; tu.Type != "tool_use" || tu.Name != tool || string(tu.Input) != args {
		t.Fatalf("%s 工具调用块：%+v", name, tu)
	}
}
