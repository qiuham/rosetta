package app_test

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/testsupport/fakeapi"
	"rosetta/testsupport/fakecodex"
)

const contextErrBody = `{"error":{"message":"Your input exceeds the context window of this model. Please adjust your input and try again.","type":"upstream_error","code":null}}`

func assertOpenAIContextError(t *testing.T, status int, body string) {
	t.Helper()
	if status != 400 {
		t.Fatalf("状态 %d，要 400：%s", status, body)
	}
	var obj struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &obj); err != nil {
		t.Fatalf("回复不是 JSON：%v %s", err, body)
	}
	if obj.Error.Type != "invalid_request_error" || obj.Error.Code != "context_length_exceeded" ||
		!strings.Contains(obj.Error.Message, "context window") {
		t.Fatalf("错误体：%s", body)
	}
}

// Codex CLI（Responses 流式直通）遇 HTTP 502 包装的上下文超限：客户端 400、规范化错误、不换号。
func TestCodexResponsesRawHTTPContextError(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{options: "      transport: http\n"})
	e.fc.Push(fakecodex.Reply{Status: 502, Body: contextErrBody})
	status, h, body := postResponses(t, e.srv.URL, piBody("gpt-6.1-sol", true))
	if h.Get("Content-Type") != "application/json" {
		t.Errorf("Content-Type=%q", h.Get("Content-Type"))
	}
	assertOpenAIContextError(t, status, body)
	if n := len(e.responses()); n != 1 {
		t.Errorf("上游收到 %d 个请求，要 1（不换号重试）", n)
	}
	if e.tokenRequests() != 0 {
		t.Errorf("不该刷新令牌")
	}
}

// Codex CLI 走 WebSocket：status 502 包装的上下文超限同样 400，不换号、不回退 HTTP。
func TestCodexResponsesRawWSContextError(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{})
	e.fc.Push(fakecodex.Reply{Status: 502, Body: contextErrBody})
	status, _, body := postResponses(t, e.srv.URL, piBody("gpt-6.1-sol", true))
	assertOpenAIContextError(t, status, body)
	reqs := e.responses()
	if len(reqs) != 1 || reqs[0].Conn == 0 {
		t.Errorf("上游正式请求 %d 个，要 1 个且走 WS：%+v", len(reqs), reqs)
	}
	if e.tokenRequests() != 0 {
		t.Errorf("不该刷新令牌")
	}
}

// Claude 入口转 Codex：上游 502 包装的上下文超限，客户端收到 Claude 格式的 400 错误。
func TestCodexClaudeConversionContextError(t *testing.T) {
	e := newEnv(t, []string{"cx01", "cx02"}, conf{options: "      transport: http\n"})
	e.fc.Push(fakecodex.Reply{Status: 502, Body: contextErrBody})
	res := e.post(context.Background(), claudeReq(true, "").body)
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if res.StatusCode != 400 || !strings.Contains(string(b), `"type":"invalid_request_error"`) ||
		!strings.Contains(string(b), "context window") {
		t.Fatalf("%d %s", res.StatusCode, b)
	}
	if n := len(e.responses()); n != 1 {
		t.Errorf("上游收到 %d 个请求，要 1", n)
	}
}

// 已输出内容后上游 response.failed 带上下文超限：只写一个精简失败事件，不泄漏原失败帧内容。
func TestCodexResponsesRawAfterOutputContextError(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{options: "      transport: http\n"})
	e.fc.Push(fakecodex.Reply{Status: 200, Events: []fakecodex.Event{
		{Name: "response.created", Data: `{"type":"response.created","response":{"id":"resp_1","model":"gpt-6.1-sol"}}`},
		{Name: "response.output_item.added", Data: `{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}`},
		{Name: "response.output_text.delta", Data: `{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"hi"}`},
		{Name: "response.failed", Data: `{"type":"response.failed","response":{"id":"resp_1","status":"failed","error":{"code":"context_length_exceeded","message":"too long"},"instructions":"secret-instructions","usage":{"input_tokens":12},"output":[{"type":"message","content":[{"type":"output_text","text":"secret-output"}]}]}}`},
	}})
	status, h, body := postResponses(t, e.srv.URL, piBody("gpt-6.1-sol", true))
	if status != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("%d %v %s", status, h, body)
	}
	if !strings.Contains(body, `"delta":"hi"`) || strings.Count(body, "event: response.failed") != 1 ||
		!strings.Contains(body, `"code":"context_length_exceeded"`) || !strings.Contains(body, `"type":"invalid_request_error"`) {
		t.Fatalf("流：%s", body)
	}
	if strings.Contains(body, "secret-instructions") || strings.Contains(body, "secret-output") || strings.Contains(body, `"usage"`) {
		t.Errorf("泄漏了原失败帧：%s", body)
	}
}

// 通用 Responses 同格式非流式直通：HTTP 200 整包 status:failed + context_length_exceeded → 400 规范化错误。
func TestResponsesWholeBodyFailedContextError(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	e.fa.Push(fakeapi.Reply{Status: 200, Body: `{"id":"resp_1","object":"response","status":"failed","error":{"code":"context_length_exceeded","message":"Your input exceeds the context window of this model."},"instructions":"secret","output":[]}`})
	status, _, body := postResponses(t, e.srv.URL, piBody("deepseek-v4-pro", false))
	assertOpenAIContextError(t, status, body)
	if strings.Contains(body, "secret") || len(e.models("/responses")) != 1 {
		t.Errorf("body=%s 上游请求=%d", body, len(e.models("/responses")))
	}
}

// 通用 Responses 上游配了 502 retry_other：上下文超限不换号、不重试，返 400。
func TestDeepSeekResponsesContextErrorNoFailover(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, `{errors: [{status: 502, signal: retry_other}]}`,
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses", key: "key-ds01"},
		apiAccount{id: "ds02", auth: account.AuthAPIKey, format: "responses", key: "key-ds02"})
	e.fa.Push(fakeapi.Reply{Status: 502, Body: contextErrBody})
	status, _, body := e.post(claudeCodeBody("deepseek-chat", false))
	if status != 400 || !strings.Contains(body, "context window") || !strings.Contains(body, `"type":"invalid_request_error"`) {
		t.Fatalf("%d %s", status, body)
	}
	reqs := e.models("/responses")
	if len(reqs) != 1 {
		t.Errorf("上游收到 %d 个请求，要 1", len(reqs))
	}
}
