package app_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/testsupport/fakeapi"
)

// chat 入口（POST /v1/chat/completions）和兼容接口 chat 格式的端到端测试。请求、回复全是合成的，形状照 OpenAI 文档的例子。
//   - chat 入口 → claude 号：走中间格式，客户端收到 chat 的流（含 include_usage 的用量块、[DONE]）或整个回复；
//   - chat 入口 → 兼容接口 chat 格式：两头直通，请求体一个字节不改（写了别名时只换 model）；
//   - claude 入口 → 兼容接口 chat 格式：走中间格式，上游收到 chat 请求，客户端收到 claude 的流；
//   - 错误：key 不对、请求不对、上游的错误。

// chatBody 是 chat 请求（合成）：系统提示、一轮工具调用、工具结果、图片。
func chatBody(model string, stream, usage bool) string {
	s := `"stream":false`
	if stream {
		s = `"stream":true`
		if usage {
			s += `,"stream_options":{"include_usage":true}`
		}
	}
	return `{"model":"` + model + `",` + s + `,"temperature":0.2,"max_tokens":1000,"messages":[` +
		`{"role":"system","content":"你是写代码的助手。"},` +
		`{"role":"user","content":"现在几点？"},` +
		`{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"clock","arguments":"{\"tz\":\"Asia/Shanghai\"}"}}]},` +
		`{"role":"tool","tool_call_id":"call_1","content":"10:00"},` +
		`{"role":"user","content":[{"type":"text","text":"图里是什么？"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgo="}}]}],` +
		`"tools":[{"type":"function","function":{"name":"clock","description":"读时钟","parameters":{"type":"object","properties":{"tz":{"type":"string"}}}}}],` +
		`"tool_choice":"auto"}`
}

// postChat 发一个 /v1/chat/completions 请求，返回状态、回复头、回复体。key 为空时不带鉴权头。
func postChat(t *testing.T, url, key, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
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

// fixCreated 把回复里的 created（claude 上游不给，网关填收到请求的时刻）换成 1795491000，好逐字节对照。
func fixCreated(s string) string {
	return createdRe.ReplaceAllString(s, `"created":1795491000`)
}

var createdRe = regexp.MustCompile(`"created":\d+`)

// chatToClaudeStream 是 chat 入口 → claude 号、流式、include_usage 时客户端收到的全部字节（假 Anthropic 回 ClaudeStream）。
const chatToClaudeStream = `data: {"id":"chatcmpl-msg_1","object":"chat.completion.chunk","created":1795491000,"model":"claude-opus-4-6","choices":[{"index":0,"delta":{"role":"assistant","content":""},"logprobs":null,"finish_reason":null}]}

data: {"id":"chatcmpl-msg_1","object":"chat.completion.chunk","created":1795491000,"model":"claude-opus-4-6","choices":[{"index":0,"delta":{"content":"你好"},"logprobs":null,"finish_reason":null}]}

data: {"id":"chatcmpl-msg_1","object":"chat.completion.chunk","created":1795491000,"model":"claude-opus-4-6","choices":[{"index":0,"delta":{},"logprobs":null,"finish_reason":"stop"}]}

data: {"id":"chatcmpl-msg_1","object":"chat.completion.chunk","created":1795491000,"model":"claude-opus-4-6","choices":[],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}

data: [DONE]

`

// TestChatToAnthropic：chat 入口 → claude 号（apikey）。上游收到 claude 格式的流式请求（系统提示、工具调用、工具结果、图片都换过去）；
// 客户端收到 chat 的流（逐字节对照）、不要用量时没有用量块、非流式时整个回复。
func TestChatToAnthropic(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*"]}`, "",
		apiAccount{id: "an01", auth: account.AuthAPIKey})
	status, h, body := postChat(t, e.srv.URL, testKey, chatBody("claude-opus-4-6", true, true))
	body = fixCreated(body)
	if status != 200 || !strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") || body != chatToClaudeStream {
		t.Fatalf("回复 %d %v：\n%s", status, h, body)
	}
	checkClaudeUpstream(t, e.models("/v1/messages")[0].Body)

	status, _, body = postChat(t, e.srv.URL, testKey, chatBody("claude-opus-4-6", true, false))
	if status != 200 || strings.Contains(body, `"usage"`) || !strings.HasSuffix(body, "data: [DONE]\n\n") {
		t.Fatalf("没要用量块：%d\n%s", status, body)
	}

	status, h, body = postChat(t, e.srv.URL, testKey, chatBody("claude-opus-4-6", false, false))
	body = fixCreated(body)
	want := `{"id":"chatcmpl-msg_1","object":"chat.completion","created":1795491000,"model":"claude-opus-4-6","choices":[{"index":0,` +
		`"message":{"role":"assistant","content":"你好"},"logprobs":null,"finish_reason":"stop"}],"usage":{"prompt_tokens":12,` +
		`"completion_tokens":5,"total_tokens":17,"prompt_tokens_details":{"cached_tokens":0},"completion_tokens_details":{"reasoning_tokens":0}}}`
	if status != 200 || h.Get("Content-Type") != "application/json" || body != want {
		t.Fatalf("非流式回复 %d %v：\n%s", status, h, body)
	}
}

// checkClaudeUpstream 查 chatBody 换成的 claude 请求：系统提示、工具调用、工具结果、图片、工具都换过去，是流式。
func checkClaudeUpstream(t *testing.T, body []byte) {
	t.Helper()
	var got struct {
		System   json.RawMessage `json:"system"`
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
		Tools  []struct{ Name string } `json:"tools"`
		Stream bool                    `json:"stream"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if !got.Stream || len(got.Messages) != 3 || got.Messages[1].Role != "assistant" || len(got.Tools) != 1 || got.Tools[0].Name != "clock" ||
		!strings.Contains(string(got.System), "你是写代码的助手。") {
		t.Fatalf("上游收到：%s", body)
	}
	for _, want := range []string{
		`{"type":"tool_use","id":"call_1","name":"clock","input":{"tz":"Asia/Shanghai"}}`,
		`{"type":"tool_result","tool_use_id":"call_1","content":[{"type":"text","text":"10:00"}]}`,
		`"media_type":"image/png","data":"iVBORw0KGgo="`,
	} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("上游收到的缺 %s：%s", want, body)
		}
	}
}

// claudeToolStream 是一条带思考和工具调用的 Anthropic 流（合成）。
const claudeToolStream = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_2\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-opus-4-6\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":10,\"cache_read_input_tokens\":90,\"output_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"要读时钟\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"signature_delta\",\"signature\":\"sig\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_1\",\"name\":\"clock\",\"input\":{}}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"tz\\\":\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"UTC\\\"}\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":20}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

// TestChatToolCalls：上游回思考和工具调用时，chat 的流里是 reasoning_content、tool_calls（先 id 和名字，再参数片段）、
// finish_reason tool_calls；非流式时 message 里是 reasoning_content、tool_calls，content 是 null。
func TestChatToolCalls(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*"]}`, "",
		apiAccount{id: "an01", auth: account.AuthAPIKey})
	e.fa.Push(fakeapi.Reply{Status: 200, Body: claudeToolStream})
	status, _, body := postChat(t, e.srv.URL, testKey, chatBody("claude-opus-4-6", true, true))
	for _, want := range []string{
		`"delta":{"reasoning_content":"要读时钟"}`,
		`"delta":{"tool_calls":[{"index":0,"id":"toolu_1","type":"function","function":{"name":"clock","arguments":""}}]}`,
		`"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"tz\":"}}]}`,
		`"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"UTC\"}"}}]}`,
		`"delta":{},"logprobs":null,"finish_reason":"tool_calls"`,
		`"usage":{"prompt_tokens":100,"completion_tokens":20,"total_tokens":120,"prompt_tokens_details":{"cached_tokens":90}`,
	} {
		if status != 200 || !strings.Contains(body, want) {
			t.Fatalf("流式回复缺 %s：%d\n%s", want, status, body)
		}
	}
	e.fa.Push(fakeapi.Reply{Status: 200, Body: claudeToolStream})
	status, _, body = postChat(t, e.srv.URL, testKey, chatBody("claude-opus-4-6", false, false))
	want := `"message":{"role":"assistant","content":null,"reasoning_content":"要读时钟","tool_calls":[{"id":"toolu_1","type":"function",` +
		`"function":{"name":"clock","arguments":"{\"tz\":\"UTC\"}"}}]},"logprobs":null,"finish_reason":"tool_calls"`
	if status != 200 || !strings.Contains(body, want) {
		t.Fatalf("非流式回复：%d\n%s", status, body)
	}
}

// TestChatErrors：key 不对回 401、请求不对回 400，都是 OpenAI 的错误体；上游（claude 号）回 429 时写成 OpenAI 的 rate_limit_error。
func TestChatErrors(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", models: ["claude-*"]}`, "",
		apiAccount{id: "an01", auth: account.AuthAPIKey})
	status, _, body := postChat(t, e.srv.URL, "wrong-key", chatBody("claude-opus-4-6", true, false))
	if status != 401 || !strings.HasPrefix(body, `{"error":{"message":`) || !strings.Contains(body, `"type":"authentication_error","param":null,"code":"invalid_api_key"}}`) {
		t.Fatalf("key 不对：%d %s", status, body)
	}
	status, _, body = postChat(t, e.srv.URL, testKey, `{"model":"claude-opus-4-6","messages":[{"role":"function","content":"x"}]}`)
	if status != 400 || !strings.Contains(body, `"type":"invalid_request_error"`) || !strings.Contains(body, "function 已废弃") {
		t.Fatalf("请求不对：%d %s", status, body)
	}
	status, _, body = postChat(t, e.srv.URL, testKey, `{"model":"claude-opus-4-6"}`)
	if status != 400 || !strings.Contains(body, "缺少 messages") {
		t.Fatalf("缺 messages：%d %s", status, body)
	}
	e.fa.Push(fakeapi.ClaudeError(429, "rate_limit_error", "慢一点"))
	status, _, body = postChat(t, e.srv.URL, testKey, chatBody("claude-opus-4-6", true, false))
	if status != 429 || body != `{"error":{"message":"慢一点","type":"rate_limit_error","param":null,"code":"rate_limit_exceeded"}}` {
		t.Fatalf("上游 429：%d %s", status, body)
	}
}

// TestChatDirectCompatible：chat 入口 → 兼容接口 chat 格式（Kimi 样子的地址）。两头直通：请求体一个字节不改，
// 流式、非流式的回复和上游的错误都原样回；上游收到 POST {地址}/chat/completions、Authorization: Bearer。
func TestChatDirectCompatible(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}/v1", models: ["kimi-*"]}`, "",
		apiAccount{id: "km01", auth: account.AuthAPIKey, format: "chat"})
	in := chatBody("kimi-k2", true, true)
	stream := fakeapi.ChatStream("chatcmpl-k1", "kimi-k2", "你好")
	e.fa.Push(fakeapi.Reply{Status: 200, Body: stream})
	status, _, body := postChat(t, e.srv.URL, testKey, in)
	if status != 200 || body != stream {
		t.Fatalf("流式回复 %d：\n%s", status, body)
	}
	reqs := e.models("/chat/completions")
	if len(reqs) != 1 {
		t.Fatalf("流式上游收到 %d 个请求", len(reqs))
	}
	if r := reqs[0]; r.Path != "/v1/chat/completions" || string(r.Body) != in || r.Header.Get("Authorization") != "Bearer test-api-key" ||
		r.Header.Get("Accept") != "text/event-stream" {
		t.Fatalf("上游收到 %s：%s %v", r.Path, r.Body, r.Header)
	}
	whole := fakeapi.ChatCompletion("chatcmpl-k2", "kimi-k2", "你好")
	nonIn := chatBody("kimi-k2", false, false)
	e.fa.Push(fakeapi.Reply{Status: 200, Body: whole})
	status, h, body := postChat(t, e.srv.URL, testKey, nonIn)
	if status != 200 || body != whole || h.Get("Content-Type") != "application/json" {
		t.Fatalf("非流式回复 %d %v：%s", status, h, body)
	}
	reqs = e.models("/chat/completions")
	if len(reqs) != 2 {
		t.Fatalf("非流式上游收到 %d 个请求", len(reqs))
	}
	if r := reqs[1]; string(r.Body) != nonIn || r.Header.Get("Accept") != "" {
		t.Fatalf("非流式直通要原文、不带 SSE Accept：%s %v", r.Body, r.Header)
	}
	e.fa.Push(fakeapi.Reply{Status: 429, Body: `{"error":{"message":"slow down","type":"rate_limit_reached_error"}}`})
	if status, _, body := postChat(t, e.srv.URL, testKey, in); status != 429 || body != `{"error":{"message":"slow down","type":"rate_limit_reached_error"}}` {
		t.Fatalf("上游的错误要原样回：%d %s", status, body)
	}
}

// TestClaudeToChat：claude 入口（Claude Code）→ 兼容接口 chat 格式（DeepSeek 样子的地址）。上游收到 chat 的流式请求
// （带 stream_options.include_usage），客户端收到 claude 的流或整个回复；用量从 chat 的 usage 换过来（缓存读 2，未缓存输入 10）。
func TestClaudeToChat(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "chat"})
	status, _, body := e.post(claudeCodeBody("deepseek-chat", true))
	if status != 200 || !strings.Contains(body, `"text_delta","text":"你好"`) || !strings.Contains(body, "event: message_stop") ||
		!strings.Contains(body, `"input_tokens":10,"cache_creation_input_tokens":0,"cache_read_input_tokens":2,"output_tokens":5`) {
		t.Fatalf("流式回复 %d：\n%s", status, body)
	}
	up := e.models("/chat/completions")[0]
	want := `{"model":"deepseek-chat","messages":[{"role":"system","content":"You are Claude Code, Anthropic's official CLI for Claude."},` +
		`{"role":"user","content":"你好"}],"max_tokens":32000,"stream":true,"stream_options":{"include_usage":true}}`
	if up.Path != "/chat/completions" || string(up.Body) != want || up.Header.Get("Authorization") != "Bearer test-api-key" || up.Header.Get("X-Api-Key") != "" {
		t.Fatalf("上游收到 %s：\n%s\n要\n%s", up.Path, up.Body, want)
	}
	status, _, body = e.post(claudeCodeBody("deepseek-chat", false))
	if status != 200 || !strings.HasPrefix(body, `{"id":"msg_chatcmpl-1","type":"message","role":"assistant","model":"deepseek-chat","content":[{"type":"text","text":"你好"}]`) {
		t.Fatalf("非流式回复 %d：\n%s", status, body)
	}
}

// TestCompatibleModelMap：兼容接口的号写了别名（model_map）时，三种格式都真的换模型名：同格式直通时只改请求原文的 model，
// 别的字节不动（概念改造报告第 6 条：以前直通不换名）。
func TestCompatibleModelMap(t *testing.T) {
	for _, c := range []struct {
		format, path string
		post         func(e *apiEnv) (int, string)
		body         string
	}{
		{"claude", "/v1/messages", func(e *apiEnv) (int, string) {
			s, _, b := e.post(claudeCodeBody("claude-opus-4-6", false))
			return s, b
		},
			claudeCodeBody("ds-v4", false)},
		{"responses", "/responses", func(e *apiEnv) (int, string) {
			s, _, b := postResponses(t, e.srv.URL, piBody("claude-opus-4-6", true))
			return s, b
		}, piBody("ds-v4", true)},
		{"chat", "/chat/completions", func(e *apiEnv) (int, string) {
			s, _, b := postChat(t, e.srv.URL, testKey, chatBody("claude-opus-4-6", true, true))
			return s, b
		}, chatBody("ds-v4", true, true)},
	} {
		e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["ds-*"], model_map: {"claude-*": ds-v4}}`, "",
			apiAccount{id: "ds01", auth: account.AuthAPIKey, format: c.format})
		if status, body := c.post(e); status != 200 {
			t.Fatalf("%s：%d %s", c.format, status, body)
		}
		if got := string(e.models(c.path)[0].Body); got != c.body {
			t.Errorf("%s 格式：上游收到\n%s\n要\n%s", c.format, got, c.body)
		}
	}
}
