package app_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/testsupport/fakeapi"
	"rosetta/testsupport/fakecodex"
)

// OpenAI 入口（POST /v1/responses）的端到端测试：客户端是合成的 pi 样子的请求（plan-features.md 9.7，没抓过真包）。
//   - 接 Codex 号、流式：直接转发，执行器按 Codex 的线上要求改请求体，回复原样转。
//   - 接 Codex 号、非流式：Codex 只收流式，走转换路，入口格式包拼成一条 response 对象。
//   - 接 DeepSeek（compatible，responses 格式）：直接转发，请求体一个字节不改。
//   - 接 Anthropic：走中间格式翻译。

// piBody 是 pi 样子的 Responses 请求（合成）。
func piBody(model string, stream bool) string {
	s := "false"
	if stream {
		s = "true"
	}
	return `{"model":"` + model + `","stream":` + s + `,"store":false,"prompt_cache_key":"pi-sess-1","temperature":0.2,` +
		`"instructions":"你是写代码的助手。","input":[{"role":"system","content":"项目在 /work。"},` +
		`{"type":"message","role":"user","content":[{"type":"input_text","text":"你好"}]}],` +
		`"reasoning":{"effort":"high","summary":"auto"},"include":["reasoning.encrypted_content"]}`
}

// postResponses 发一个 /v1/responses 请求，返回状态、回复头、回复体。
func postResponses(t *testing.T, url, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url+"/v1/responses", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testKey)
	req.Header.Set("Session_id", "pi-sess-1")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(b)
}

// TestResponsesDirectCodex：OpenAI 入口 → Codex 号，流式。请求照官方 Codex 组装（store、stream、include、
// 删 temperature、prompt_cache_key 换成上游会话号、instructions 和 system 消息并成基本指令那条 developer 消息），
// 回复直通：和假服务发的逐字节相同。
func TestResponsesDirectCodex(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	rep := fakecodex.Text("resp_1", "你好")
	e.fc.Push(rep)
	status, h, body := postResponses(t, e.srv.URL, piBody("gpt-6.1-sol", true))
	if status != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("回复 %d %v：%s", status, h, body)
	}
	var want strings.Builder
	for _, ev := range rep.Events {
		want.WriteString("event: " + ev.Name + "\ndata: " + ev.Data + "\n\n")
	}
	if body != want.String() {
		t.Fatalf("客户端收到的和上游发的不同：\n%s\n要：\n%s", body, want.String())
	}
	if h.Get("X-Codex-Primary-Used-Percent") != "12" {
		t.Errorf("上游的回复头没转：%v", h)
	}
	reqs := e.responses()
	if len(reqs) != 1 {
		t.Fatalf("上游收到 %d 个请求", len(reqs))
	}
	checkPiUpstream(t, reqs[0])
	bearer(t, reqs[0], "test-access-cx01")
}

// checkPiUpstream：pi 的请求照官方 Codex 组装以后的样子。
func checkPiUpstream(t *testing.T, r fakecodex.Recorded) {
	t.Helper()
	got := upstreamBody(t, r)
	if got["store"] != false || got["stream"] != true || got["temperature"] != nil || got["prompt_cache_key"] == "pi-sess-1" ||
		got["prompt_cache_key"] != r.Header.Get("Session-Id") || officialSystem(got) != "你是写代码的助手。\n\n项目在 /work。" {
		t.Fatalf("上游收到：%s", r.Body)
	}
	if rs := got["reasoning"].(map[string]any); rs["effort"] != "high" || rs["summary"] != "auto" || rs["context"] != "all_turns" {
		t.Fatalf("reasoning：%v", rs)
	}
}

// TestResponsesCodexNonStream：客户端要非流式，Codex 只收流式：走转换路，上游照样收流式请求，客户端收到一个 response 对象。
func TestResponsesCodexNonStream(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	e.fc.Push(fakecodex.Reasoning("resp_2", "想一下", "gAAAA-enc", "你好"))
	status, h, body := postResponses(t, e.srv.URL, piBody("gpt-6.1-sol", false))
	if status != 200 || h.Get("Content-Type") != "application/json" {
		t.Fatalf("回复 %d %v：%s", status, h, body)
	}
	var resp struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Output []struct {
			Type             string `json:"type"`
			EncryptedContent string `json:"encrypted_content"`
			Content          []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("%v：%s", err, body)
	}
	if resp.ID != "resp_2" || resp.Status != "completed" || len(resp.Output) != 2 || resp.Output[0].EncryptedContent != "gAAAA-enc" ||
		resp.Output[1].Content[0].Text != "你好" {
		t.Fatalf("回复：%s", body)
	}
	got := upstreamBody(t, e.responses()[0])
	if got["stream"] != true || got["store"] != false {
		t.Fatalf("上游收到：%s", e.responses()[0].Body)
	}
}

// TestResponsesDirectCompatible：OpenAI 入口 → DeepSeek（compatible，responses 格式）。直接转发：
// 请求体一个字节不改，流式和非流式的回复都原样回。
func TestResponsesDirectCompatible(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	in := piBody("deepseek-v4-pro", true)
	stream := fakeapi.ResponsesStream("resp_3", "你好")
	e.fa.Push(fakeapi.Reply{Status: 200, Body: stream})
	status, _, body := postResponses(t, e.srv.URL, in)
	if status != 200 || body != stream {
		t.Fatalf("流式回复 %d：\n%s", status, body)
	}
	reqs := e.models("/responses")
	if len(reqs) != 1 {
		t.Fatalf("流式上游收到 %d 个请求", len(reqs))
	}
	if string(reqs[0].Body) != in || reqs[0].Header.Get("Authorization") != "Bearer test-api-key" ||
		reqs[0].Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("流式上游收到：%s %v", reqs[0].Body, reqs[0].Header)
	}
	whole := `{"id":"resp_4","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"你好"}]}]}`
	nonIn := piBody("deepseek-v4-pro", false)
	e.fa.Push(fakeapi.Reply{Status: 200, Body: whole})
	status, h, body := postResponses(t, e.srv.URL, nonIn)
	if status != 200 || body != whole || h.Get("Content-Type") != "application/json" {
		t.Fatalf("非流式回复 %d %v：%s", status, h, body)
	}
	reqs = e.models("/responses")
	if len(reqs) != 2 {
		t.Fatalf("非流式上游收到 %d 个请求", len(reqs))
	}
	if string(reqs[1].Body) != nonIn || reqs[1].Header.Get("Accept") != "" {
		t.Fatalf("非流式直通要原文、不带 SSE Accept：%s %v", reqs[1].Body, reqs[1].Header)
	}
	e.fa.Push(fakeapi.Reply{Status: 429, Body: `{"error":{"message":"slow down","type":"rate_limit_error"}}`})
	if status, _, body := postResponses(t, e.srv.URL, in); status != 429 || body != `{"error":{"message":"slow down","type":"rate_limit_error"}}` {
		t.Fatalf("上游的错误要原样回：%d %s", status, body)
	}
}

// TestResponsesToAnthropic：OpenAI 入口 → Anthropic（apikey 号），流式。走中间格式翻译：上游收到 claude 格式的流式请求，
// 客户端收到 Responses 流。
func TestResponsesToAnthropic(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*"]}`, "",
		apiAccount{id: "an01", auth: account.AuthAPIKey})
	status, h, body := postResponses(t, e.srv.URL, piBody("claude-opus-4-6", true))
	if status != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("回复 %d %v：%s", status, h, body)
	}
	evs := sseEvents(t, strings.NewReader(body))
	text := ""
	for _, ev := range evs {
		if ev.Name == "response.output_text.delta" {
			text += ev.Data["delta"].(string)
		}
	}
	last := evs[len(evs)-1]
	usage := last.Data["response"].(map[string]any)["usage"].(map[string]any)
	if text != "你好" || evs[0].Name != "response.created" || last.Name != "response.completed" ||
		mustJSON(t, []any{usage["input_tokens"], usage["output_tokens"]}) != "[12,5]" {
		t.Fatalf("客户端收到：%s", body)
	}
	reqs := e.models("/v1/messages")
	var got map[string]any
	if err := json.Unmarshal(reqs[0].Body, &got); err != nil {
		t.Fatal(err)
	}
	if mustJSON(t, []any{got["stream"], got["max_tokens"], got["model"], got["thinking"], got["output_config"]}) !=
		`[true,32000,"claude-opus-4-6",{"type":"adaptive"},{"effort":"high"}]` ||
		reqs[0].Header.Get("X-Api-Key") != "test-api-key" || !strings.Contains(reqs[0].Path, "?beta=true") {
		t.Fatalf("上游收到 %s：%s", reqs[0].Path, reqs[0].Body)
	}
	if sys := mustJSON(t, got["system"]); sys != `[{"text":"你是写代码的助手。","type":"text"},{"text":"项目在 /work。","type":"text"}]` {
		t.Fatalf("系统提示：%s", sys)
	}
}

// TestResponsesToAnthropicNonStream：客户端要非流式时收到一个 response 对象；上游的错误换成 OpenAI 的错误体。
func TestResponsesToAnthropicNonStream(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*"]}`, "",
		apiAccount{id: "an01", auth: account.AuthAPIKey})
	status, _, body := postResponses(t, e.srv.URL, piBody("claude-opus-4-6", false))
	var resp struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Output []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || status != 200 {
		t.Fatalf("%d %v：%s", status, err, body)
	}
	if resp.ID != "resp_msg_1" || resp.Status != "completed" || resp.Output[0].Content[0].Text != "你好" {
		t.Fatalf("非流式回复：%s", body)
	}
	e.fa.Push(fakeapi.ClaudeError(429, "rate_limit_error", "slow down"))
	status, _, body = postResponses(t, e.srv.URL, piBody("claude-opus-4-6", true))
	if status != 429 || body != `{"error":{"message":"slow down","type":"rate_limit_error","param":null,"code":"rate_limit_exceeded"}}` {
		t.Fatalf("错误：%d %s", status, body)
	}
}

// TestResponsesBadKey：key 不对时回 OpenAI 格式的 401。
func TestResponsesBadKey(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+"/v1/responses", strings.NewReader(piBody("gpt-6.1-sol", true)))
	req.Header.Set("Authorization", "Bearer wrong")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b := readAll(t, res.Body)
	if res.StatusCode != 401 || string(b) != `{"error":{"message":"key 不对","type":"authentication_error","param":null,"code":"invalid_api_key"}}` {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	_, _, body := postResponses(t, e.srv.URL, `{"model":"gpt-6.1-sol","input":"hi","previous_response_id":"resp_0"}`)
	if !strings.Contains(body, "previous_response_id") || !strings.Contains(body, `"type":"invalid_request_error"`) {
		t.Fatalf("previous_response_id：%s", body)
	}
}
