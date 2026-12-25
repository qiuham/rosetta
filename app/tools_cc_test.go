package app_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/testsupport/fakeapi"
)

// Claude Code 入口转通用 Chat / Responses 上游的端到端测试：多轮工具往返、思考回传、结果媒体和错误前缀、
// 工具名缩短、签名换模型/换号/strip_thinking、以及直通请求不被转换路径改动。

func testJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ccTools(names ...string) []any {
	out := make([]any, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]any{
			"name": n, "description": n + " 工具",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
		})
	}
	return out
}

func ccRequest(t *testing.T, model string, stream bool, tools []any, choice any, messages []any) string {
	t.Helper()
	m := map[string]any{
		"model": model, "max_tokens": 4000, "stream": stream,
		"system":   "你是助手",
		"tools":    tools,
		"messages": messages,
	}
	if choice != nil {
		m["tool_choice"] = choice
	}
	return testJSON(t, m)
}

// chatToolSSE 是一条合成 Chat 流：思考 + 两个并行工具调用 + 用量（缓存读 2）。
func chatToolSSE(t *testing.T, model string) string {
	t.Helper()
	chunk := func(delta map[string]any, finish any, choices []any, usage any) string {
		if choices == nil {
			choices = []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}
		}
		body := map[string]any{
			"id": "chatcmpl-t1", "object": "chat.completion.chunk", "created": 1795491000,
			"model": model, "choices": choices,
		}
		if usage != nil {
			body["usage"] = usage
		}
		return "data: " + testJSON(t, body) + "\n\n"
	}
	toolDelta := func(i int, fields map[string]any) string {
		return chunk(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": fields}}}, nil, nil, nil)
	}
	var b strings.Builder
	b.WriteString(chunk(map[string]any{"role": "assistant", "reasoning_content": "先读文件"}, nil, nil, nil))
	b.WriteString(chunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 0, "id": "call_1", "type": "function", "function": map[string]any{"name": "Read", "arguments": ""},
	}}}, nil, nil, nil))
	b.WriteString(toolDelta(0, map[string]any{"arguments": `{"path":`}))
	b.WriteString(toolDelta(0, map[string]any{"arguments": `"a.go"}`}))
	b.WriteString(chunk(map[string]any{"tool_calls": []any{map[string]any{
		"index": 1, "id": "call_2", "type": "function", "function": map[string]any{"name": "Grep", "arguments": ""},
	}}}, nil, nil, nil))
	b.WriteString(toolDelta(1, map[string]any{"arguments": `{"pattern":"x"}`}))
	b.WriteString(chunk(map[string]any{}, "tool_calls", nil, nil))
	b.WriteString(chunk(nil, nil, []any{}, map[string]any{
		"prompt_tokens": 12, "completion_tokens": 5, "total_tokens": 17,
		"prompt_tokens_details": map[string]any{"cached_tokens": 2},
	}))
	b.WriteString("data: [DONE]\n\n")
	return b.String()
}

func readClaudeTurn(t *testing.T, stream bool, status int, body string) ([]block, string) {
	t.Helper()
	if status != 200 {
		t.Fatalf("状态 %d：%s", status, body)
	}
	if stream {
		return assemble(t, sseEvents(t, strings.NewReader(body)))
	}
	var msg struct {
		Content    []block `json:"content"`
		StopReason string  `json:"stop_reason"`
	}
	if err := json.Unmarshal([]byte(body), &msg); err != nil {
		t.Fatalf("不是 Claude JSON：%v\n%s", err, body)
	}
	return msg.Content, msg.StopReason
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("不是对象：%#v", v)
	}
	return m
}

func asList(t *testing.T, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("不是数组：%#v", v)
	}
	return l
}

func upstreamJSON(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		t.Fatalf("上游请求不是 JSON：%v\n%s", err, body)
	}
	return m
}

func findMsg(messages []any, role string, index int) map[string]any {
	n := 0
	for _, x := range messages {
		m := x.(map[string]any)
		if m["role"] == role {
			if n == index {
				return m
			}
			n++
		}
	}
	return nil
}

// TestClaudeToChatToolRoundTrip：Claude 入口 → Chat 上游两轮工具调用。覆盖并行工具结果乱序、媒体提升、
// is_error 前缀、默认/always/never 三种 reasoning_passback，以及流式和非流式入口。
func TestClaudeToChatToolRoundTrip(t *testing.T) {
	type tc struct {
		name      string
		opts      string
		stream    bool
		wantOld   bool
		wantTool  bool
		finalText string
	}
	for _, c := range []tc{
		{"默认_tool_calls_流式", "", true, false, true, "完成"},
		{"always_流式", `{reasoning_passback: always}`, true, true, true, "完成"},
		{"never_流式", `{reasoning_passback: never}`, true, false, false, "完成"},
		{"默认_tool_calls_非流式", "", false, false, true, "完成"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, c.opts,
				apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "chat"})
			e.fa.Push(fakeapi.Reply{Status: 200, Body: chatToolSSE(t, "deepseek-chat")})

			first := ccRequest(t, "deepseek-chat", c.stream, ccTools("Read", "Grep"),
				map[string]any{"type": "auto"}, []any{
					map[string]any{"role": "user", "content": "读一下 a.go 和搜 x"},
				})
			status, _, body := e.post(first)
			content, stop := readClaudeTurn(t, c.stream, status, body)
			if stop != "tool_use" || len(content) != 3 {
				t.Fatalf("第一轮内容和停止原因：%v %s", content, stop)
			}
			if content[0]["type"] != "thinking" || content[0]["thinking"] != "先读文件" {
				t.Fatalf("思考块：%v", content[0])
			}
			if content[1]["type"] != "tool_use" || content[1]["id"] != "call_1" || content[1]["name"] != "Read" {
				t.Fatalf("第一个工具：%v", content[1])
			}
			if content[2]["type"] != "tool_use" || content[2]["id"] != "call_2" || content[2]["name"] != "Grep" {
				t.Fatalf("第二个工具：%v", content[2])
			}
			if !strings.Contains(body, `"input_tokens":10`) || !strings.Contains(body, `"cache_read_input_tokens":2`) ||
				!strings.Contains(body, `"output_tokens":5`) {
				t.Errorf("Claude 回复里没有换算后的用量：%s", body)
			}
			up0 := upstreamJSON(t, e.models("/chat/completions")[0].Body)
			if up0["model"] != "deepseek-chat" || up0["stream"] != true || up0["tool_choice"] != "auto" {
				t.Errorf("第一轮上游基础字段：%s", e.models("/chat/completions")[0].Body)
			}
			if opts, _ := up0["stream_options"].(map[string]any); opts["include_usage"] != true {
				t.Errorf("没带 include_usage：%s", e.models("/chat/completions")[0].Body)
			}

			e.fa.Push(fakeapi.Reply{Status: 200, Body: fakeapi.ChatStream("chatcmpl-2", "deepseek-chat", c.finalText)})
			toolResults := []any{
				map[string]any{"type": "tool_result", "tool_use_id": "call_2", "is_error": true, "content": "搜不了"},
				map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": []any{
					map[string]any{"type": "text", "text": "读到了"},
					map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}},
				}},
				map[string]any{"type": "text", "text": "看图"},
			}
			second := ccRequest(t, "deepseek-chat", c.stream, ccTools("Read", "Grep"),
				map[string]any{"type": "auto"}, []any{
					map[string]any{"role": "user", "content": "之前"},
					map[string]any{"role": "assistant", "content": []any{
						map[string]any{"type": "thinking", "thinking": "旧思考", "signature": ""},
						map[string]any{"type": "text", "text": "旧回答"},
					}},
					map[string]any{"role": "user", "content": "读一下 a.go 和搜 x"},
					map[string]any{"role": "assistant", "content": content},
					map[string]any{"role": "user", "content": toolResults},
				})
			status, _, body = e.post(second)
			content2, stop2 := readClaudeTurn(t, c.stream, status, body)
			if stop2 != "end_turn" || len(content2) != 1 || content2[0]["type"] != "text" || content2[0]["text"] != c.finalText {
				t.Fatalf("第二轮回复：%v %s", content2, stop2)
			}

			reqs := e.models("/chat/completions")
			if len(reqs) != 2 {
				t.Fatalf("上游收到 %d 次请求", len(reqs))
			}
			up := upstreamJSON(t, reqs[1].Body)
			msgs := asList(t, up["messages"])
			// system、之前、旧 assistant、用户读、带工具的 assistant、tool1、tool2、媒体 user
			if len(msgs) != 8 {
				t.Fatalf("第二轮上游消息条数 %d：%s", len(msgs), reqs[1].Body)
			}
			oldAsst := asMap(t, msgs[2])
			if oldAsst["content"] != "旧回答" {
				t.Errorf("旧回答：%v", oldAsst)
			}
			_, hasOldThink := oldAsst["reasoning_content"]
			if hasOldThink != c.wantOld {
				t.Errorf("旧纯文本轮思考回传=%v，要 %v：%v", hasOldThink, c.wantOld, oldAsst)
			}
			toolAsst := asMap(t, msgs[4])
			if got, ok := toolAsst["reasoning_content"].(string); ok != c.wantTool || (ok && got != "先读文件") {
				t.Errorf("工具轮思考回传=%q，要 %v：%v", got, c.wantTool, toolAsst)
			}
			calls := asList(t, toolAsst["tool_calls"])
			if len(calls) != 2 || asMap(t, calls[0])["id"] != "call_1" || asMap(t, calls[1])["id"] != "call_2" {
				t.Errorf("工具调用顺序：%v", calls)
			}
			// 结果按调用顺序写成连续 tool 消息，虽然客户端把 call_2 放前面。
			t1, t2 := asMap(t, msgs[5]), asMap(t, msgs[6])
			if t1["role"] != "tool" || t1["tool_call_id"] != "call_1" || !strings.Contains(t1["content"].(string), "读到了") ||
				!strings.Contains(t1["content"].(string), toolMediaMovedMarkerForTest) {
				t.Errorf("tool 1：%v", t1)
			}
			if t2["role"] != "tool" || t2["tool_call_id"] != "call_2" || t2["content"] != "Error: 搜不了" {
				t.Errorf("tool 2：%v", t2)
			}
			mediaMsg := asMap(t, msgs[7])
			parts := asList(t, mediaMsg["content"])
			if len(parts) != 3 {
				t.Fatalf("媒体 user 消息：%v", mediaMsg)
			}
			if asMap(t, parts[0])["text"] != "[Tool output media for call call_1]" ||
				!strings.Contains(mustJSON(t, parts[1]), "data:image/png;base64,iVBORw0KGgo=") ||
				asMap(t, parts[2])["text"] != "看图" {
				t.Errorf("媒体/后续文字：%v", parts)
			}
		})
	}
}

const toolMediaMovedMarkerForTest = "[Tool output media moved to the following user message]"

// TestClaudeToChatLongToolName：超长工具名跨两轮保持同一个短名；tool_choice 和目标工具一致；客户端看到原名。
func TestClaudeToChatLongToolName(t *testing.T) {
	long := strings.Repeat("t", 70)
	short := long[:64]
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "chat"})
	stream := chatToolSSE(t, "deepseek-chat")
	stream = strings.ReplaceAll(stream, `"name":"Read"`, `"name":`+testJSON(t, short))
	stream = strings.ReplaceAll(stream, `"name":"Grep"`, `"name":`+testJSON(t, short))
	e.fa.Push(fakeapi.Reply{Status: 200, Body: stream})
	choice := map[string]any{"type": "tool", "name": long}
	first := ccRequest(t, "deepseek-chat", false, ccTools(long), choice, []any{
		map[string]any{"role": "user", "content": "用一下"},
	})
	status, _, body := e.post(first)
	content, _ := readClaudeTurn(t, false, status, body)
	if len(content) != 3 || content[1]["type"] != "tool_use" || content[1]["name"] != long ||
		content[2]["type"] != "tool_use" || content[2]["name"] != long {
		t.Fatalf("客户端应看到原工具名：%v", content)
	}
	up0 := upstreamJSON(t, e.models("/chat/completions")[0].Body)
	tool0 := asMap(t, asList(t, up0["tools"])[0])
	if asMap(t, tool0["function"])["name"] != short {
		t.Errorf("工具表短名：%s", e.models("/chat/completions")[0].Body)
	}
	if asMap(t, up0["tool_choice"])["function"].(map[string]any)["name"] != short {
		t.Errorf("tool_choice 短名：%s", e.models("/chat/completions")[0].Body)
	}
	e.fa.Push(fakeapi.Reply{Status: 200, Body: fakeapi.ChatStream("chatcmpl-2", "deepseek-chat", "完成")})
	second := ccRequest(t, "deepseek-chat", false, ccTools(long), choice, []any{
		map[string]any{"role": "user", "content": "用一下"},
		map[string]any{"role": "assistant", "content": content},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "ok"},
		}},
	})
	status, _, body = e.post(second)
	content2, _ := readClaudeTurn(t, false, status, body)
	if len(content2) != 1 || content2[0]["text"] != "完成" {
		t.Fatalf("第二轮：%v", content2)
	}
	up1 := upstreamJSON(t, e.models("/chat/completions")[1].Body)
	if asMap(t, asList(t, up1["tools"])[0])["function"].(map[string]any)["name"] != short ||
		asMap(t, up1["tool_choice"])["function"].(map[string]any)["name"] != short {
		t.Errorf("第二轮工具名或 choice 没保持短名：%s", e.models("/chat/completions")[1].Body)
	}
	asst := asMap(t, findMsg(asList(t, up1["messages"]), "assistant", 0))
	call := asMap(t, asList(t, asst["tool_calls"])[0])
	if call["function"].(map[string]any)["name"] != short {
		t.Errorf("第二轮历史工具调用没保持短名：%v", call)
	}
}

// responsesToolSSE 是一条合成 Responses 流：思考（带 encrypted_content）+ 工具调用 + 用量。
func responsesToolSSE(t *testing.T, model, toolName string) string {
	t.Helper()
	ev := func(name string, data any) string { return "event: " + name + "\ndata: " + testJSON(t, data) + "\n\n" }
	reasoning := map[string]any{"id": "rs_1", "type": "reasoning", "summary": []any{
		map[string]any{"type": "summary_text", "text": "先读"},
	}, "encrypted_content": "rs1.enc-1"}
	args := `{"path":"a.go"}`
	call := map[string]any{"id": "fc_1", "type": "function_call", "call_id": "call_1", "name": toolName, "arguments": args}
	resp := func(status string, output []any) map[string]any {
		return map[string]any{
			"id": "resp_1", "object": "response", "status": status, "model": model, "output": output,
			"usage": map[string]any{"input_tokens": 12, "output_tokens": 5, "total_tokens": 17},
		}
	}
	return ev("response.created", map[string]any{"type": "response.created", "response": resp("in_progress", []any{})}) +
		ev("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0,
			"item": map[string]any{"id": "rs_1", "type": "reasoning", "summary": []any{}}}) +
		ev("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": reasoning}) +
		ev("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 1,
			"item": map[string]any{"id": "fc_1", "type": "function_call", "call_id": "call_1", "name": toolName, "arguments": ""}}) +
		ev("response.function_call_arguments.delta", map[string]any{"type": "response.function_call_arguments.delta",
			"item_id": "fc_1", "output_index": 1, "delta": `{"path":"a.go"}`}) +
		ev("response.function_call_arguments.done", map[string]any{"type": "response.function_call_arguments.done",
			"item_id": "fc_1", "output_index": 1, "arguments": args}) +
		ev("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 1, "item": call}) +
		ev("response.completed", map[string]any{"type": "response.completed", "response": resp("completed", []any{reasoning, call})})
}

func responsesInput(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	obj := upstreamJSON(t, body)
	raw, ok := obj["input"].([]any)
	if !ok {
		t.Fatalf("input 不是数组（空对话写 null）：%s", body)
	}
	out := make([]map[string]any, 0, len(raw))
	for _, x := range raw {
		out = append(out, asMap(t, x))
	}
	return out
}

func inputHasType(items []map[string]any, typ string) bool {
	for _, it := range items {
		if it["type"] == typ {
			return true
		}
	}
	return false
}

// TestClaudeToResponsesToolRoundTrip：Claude 入口 → 通用 Responses 上游两轮 rs1 签名往返、结果媒体和错误前缀；
// 换模型丢掉思考签名；invalid_encrypted_content 同号删思考重试。
func TestClaudeToResponsesToolRoundTrip(t *testing.T) {
	for _, stream := range []bool{true, false} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`,
				`{errors: [{status: 400, code: invalid_encrypted_content, signal: strip_thinking}]}`,
				apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
			e.fa.Push(fakeapi.Reply{Status: 200, Body: responsesToolSSE(t, "deepseek-chat", "Read")})
			first := ccRequest(t, "deepseek-chat", stream, ccTools("Read"), nil, []any{
				map[string]any{"role": "user", "content": "读一下"},
			})
			status, _, body := e.post(first)
			content, stop := readClaudeTurn(t, stream, status, body)
			if stop != "tool_use" || len(content) != 2 {
				t.Fatalf("第一轮：%v %s", content, stop)
			}
			sig, _ := content[0]["signature"].(string)
			if content[0]["type"] != "thinking" || content[0]["thinking"] != "先读" || !strings.HasPrefix(sig, "rs1.responses.") {
				t.Fatalf("思考块签名：%v", content[0])
			}
			if content[1]["type"] != "tool_use" || content[1]["id"] != "call_1" || content[1]["name"] != "Read" {
				t.Fatalf("工具块：%v", content[1])
			}
			r0 := e.models("/responses")[0]
			up0 := upstreamJSON(t, r0.Body)
			if up0["stream"] != true || up0["max_output_tokens"] != float64(4000) {
				t.Errorf("第一轮通用字段不对：%s", r0.Body)
			}
			for _, k := range []string{"reasoning", "include", "parallel_tool_calls", "tool_choice"} {
				if _, ok := up0[k]; ok {
					t.Errorf("第一轮不该写 %s：%s", k, r0.Body)
				}
			}
			for _, x := range asList(t, up0["tools"]) {
				if asMap(t, x)["strict"] != false {
					t.Errorf("工具应写 strict:false：%v", x)
				}
			}
			if inputHasType(responsesInput(t, r0.Body), "reasoning") {
				t.Errorf("第一轮上游 input 不该有推理项：%s", r0.Body)
			}

			// 第二轮：同一模型、同账号，签名要原样回到上游；结果带 is_error 和图片。
			e.fa.Push(fakeapi.Reply{Status: 200, Body: fakeapi.ResponsesStream("resp_2", "完成")})
			toolResults := []any{
				map[string]any{"type": "tool_result", "tool_use_id": "call_1", "is_error": true, "content": []any{
					map[string]any{"type": "text", "text": "读到了"},
					map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}},
				}},
			}
			second := ccRequest(t, "deepseek-chat", stream, ccTools("Read"), nil, []any{
				map[string]any{"role": "user", "content": "读一下"},
				map[string]any{"role": "assistant", "content": content},
				map[string]any{"role": "user", "content": toolResults},
			})
			status, _, body = e.post(second)
			content2, stop2 := readClaudeTurn(t, stream, status, body)
			if stop2 != "end_turn" || len(content2) != 1 || content2[0]["text"] != "完成" {
				t.Fatalf("第二轮：%v %s", content2, stop2)
			}
			req1 := e.models("/responses")[1]
			if req1.Header.Get("Accept") != "text/event-stream" {
				t.Errorf("跨格式转换上游要 SSE Accept：%v", req1.Header)
			}
			items1 := responsesInput(t, req1.Body)
			foundReasoning, foundCall, foundOutput := false, false, false
			reasoningIdx, callIdx, outputIdx := -1, -1, -1
			for i, it := range items1 {
				if it["type"] == "reasoning" && it["encrypted_content"] == "rs1.enc-1" {
					foundReasoning = true
					reasoningIdx = i
					if _, ok := it["id"]; ok {
						t.Errorf("通用 Responses 推理项不该写 id：%v", it)
					}
					if _, ok := it["acct"]; ok {
						t.Errorf("内部 acct 不能进上游：%v", it)
					}
				}
				if it["type"] == "function_call" && it["call_id"] == "call_1" {
					foundCall = true
					callIdx = i
					if it["name"] != "Read" {
						t.Errorf("工具调用名：%v", it)
					}
				}
				if it["type"] == "function_call_output" && it["call_id"] == "call_1" {
					foundOutput = true
					outputIdx = i
					out := asList(t, it["output"])
					if len(out) != 2 || asMap(t, out[0])["type"] != "input_text" || asMap(t, out[0])["text"] != "Error: 读到了" ||
						asMap(t, out[1])["type"] != "input_image" {
						t.Errorf("工具结果输出：%v", out)
					}
				}
			}
			if !foundReasoning || !foundCall || !foundOutput {
				t.Errorf("第二轮上游 input：reasoning=%v call=%v output=%v\n%s", foundReasoning, foundCall, foundOutput, req1.Body)
			}
			if !(reasoningIdx >= 0 && reasoningIdx < callIdx && callIdx < outputIdx) {
				t.Errorf("历史顺序应为 reasoning → function_call → function_call_output：%d %d %d", reasoningIdx, callIdx, outputIdx)
			}

			// 换模型：签名里的模型对不上，思考项丢掉，工具调用和结果仍保留。
			e.fa.Push(fakeapi.Reply{Status: 200, Body: fakeapi.ResponsesStream("resp_3", "完成")})
			changed := ccRequest(t, "deepseek-other", stream, ccTools("Read"), nil, []any{
				map[string]any{"role": "user", "content": "读一下"},
				map[string]any{"role": "assistant", "content": content},
				map[string]any{"role": "user", "content": toolResults},
			})
			status, _, body = e.post(changed)
			content3, _ := readClaudeTurn(t, stream, status, body)
			if len(content3) != 1 || content3[0]["text"] != "完成" {
				t.Fatalf("换模型回复：%v", content3)
			}
			req2 := e.models("/responses")[2]
			items2 := responsesInput(t, req2.Body)
			if inputHasType(items2, "reasoning") || !inputHasType(items2, "function_call") || !inputHasType(items2, "function_call_output") {
				t.Errorf("换模型后 input：%s", req2.Body)
			}

			// strip_thinking：上游 400 invalid_encrypted_content 后同号删思考再试一次。
			e.fa.Push(fakeapi.Reply{Status: 400, Body: `{"error":{"type":"invalid_request_error","code":"invalid_encrypted_content","message":"坏签名"}}`},
				fakeapi.Reply{Status: 200, Body: fakeapi.ResponsesStream("resp_4", "完成")})
			before := len(e.models("/responses"))
			status, _, body = e.post(second)
			content4, _ := readClaudeTurn(t, stream, status, body)
			if len(content4) != 1 || content4[0]["text"] != "完成" {
				t.Fatalf("strip 重试回复：%v", content4)
			}
			reqs := e.models("/responses")
			if len(reqs) != before+2 {
				t.Fatalf("strip 重试应多 2 个上游请求，实际 %d", len(reqs)-before)
			}
			if !inputHasType(responsesInput(t, reqs[before].Body), "reasoning") {
				t.Errorf("strip 前应带思考：%s", reqs[before].Body)
			}
			itemsRetry := responsesInput(t, reqs[before+1].Body)
			if inputHasType(itemsRetry, "reasoning") {
				t.Errorf("strip 后不应带思考：%s", reqs[before+1].Body)
			}
			if !inputHasType(itemsRetry, "function_call") || !inputHasType(itemsRetry, "function_call_output") {
				t.Errorf("strip 后工具调用和结果要保留：%s", reqs[before+1].Body)
			}
		})
	}
}

// TestClaudeToResponsesAccountSwitch：第二轮第一次尝试遇到限流，换号重试时签名里的账号标记对不上，思考项被丢掉。
func TestClaudeToResponsesAccountSwitch(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`,
		`{errors: [{status: 429, signal: retry_other}]}`,
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses", key: "key-ds01"},
		apiAccount{id: "ds02", auth: account.AuthAPIKey, format: "responses", key: "key-ds02"})
	e.fa.Push(fakeapi.Reply{Status: 200, Body: responsesToolSSE(t, "deepseek-chat", "Read")})
	first := ccRequest(t, "deepseek-chat", true, ccTools("Read"), nil, []any{
		map[string]any{"role": "user", "content": "读一下"},
	})
	status, _, body := e.post(first)
	content, _ := readClaudeTurn(t, true, status, body)
	e.fa.Push(fakeapi.Reply{Status: 429, Body: `{"error":{"type":"rate_limit_error","code":"rate_limit_exceeded","message":"限流"}}`},
		fakeapi.Reply{Status: 200, Body: fakeapi.ResponsesStream("resp_2", "完成")})
	second := ccRequest(t, "deepseek-chat", true, ccTools("Read"), nil, []any{
		map[string]any{"role": "user", "content": "读一下"},
		map[string]any{"role": "assistant", "content": content},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "ok"},
		}},
	})
	status, _, body = e.post(second)
	content2, _ := readClaudeTurn(t, true, status, body)
	if len(content2) != 1 || content2[0]["text"] != "完成" {
		t.Fatalf("换号后回复：%v", content2)
	}
	reqs := e.models("/responses")
	if len(reqs) != 3 {
		t.Fatalf("上游请求数 %d，要 3（第一轮、限流、换号）", len(reqs))
	}
	if !inputHasType(responsesInput(t, reqs[1].Body), "reasoning") {
		t.Errorf("同号第一次尝试应带思考：%s", reqs[1].Body)
	}
	if inputHasType(responsesInput(t, reqs[2].Body), "reasoning") {
		t.Errorf("换号后应丢思考：%s", reqs[2].Body)
	}
	items2 := responsesInput(t, reqs[2].Body)
	if !inputHasType(items2, "function_call") || !inputHasType(items2, "function_call_output") {
		t.Errorf("换号后工具调用和结果要保留：%s", reqs[2].Body)
	}
	a1, a2 := reqs[1].Header.Get("Authorization"), reqs[2].Header.Get("Authorization")
	if a1 == a2 || (a1 != "Bearer key-ds01" && a1 != "Bearer key-ds02") ||
		(a2 != "Bearer key-ds01" && a2 != "Bearer key-ds02") {
		t.Errorf("换号后鉴权头没切换：%q -> %q", a1, a2)
	}
}

// TestClaudeToResponsesLongToolName：Responses 上游同样保持跨轮短名和 tool_choice 一致。
func TestClaudeToResponsesLongToolName(t *testing.T) {
	long := strings.Repeat("t", 70)
	short := long[:64]
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	e.fa.Push(fakeapi.Reply{Status: 200, Body: responsesToolSSE(t, "deepseek-chat", short)})
	choice := map[string]any{"type": "tool", "name": long}
	first := ccRequest(t, "deepseek-chat", false, ccTools(long), choice, []any{
		map[string]any{"role": "user", "content": "用一下"},
	})
	status, _, body := e.post(first)
	content, _ := readClaudeTurn(t, false, status, body)
	if len(content) != 2 || content[1]["name"] != long {
		t.Fatalf("客户端应看到原工具名：%v", content)
	}
	up0 := upstreamJSON(t, e.models("/responses")[0].Body)
	if asMap(t, asList(t, up0["tools"])[0])["name"] != short ||
		asMap(t, up0["tool_choice"])["name"] != short {
		t.Errorf("第一轮短名：%s", e.models("/responses")[0].Body)
	}
	e.fa.Push(fakeapi.Reply{Status: 200, Body: fakeapi.ResponsesStream("resp_2", "完成")})
	second := ccRequest(t, "deepseek-chat", false, ccTools(long), choice, []any{
		map[string]any{"role": "user", "content": "用一下"},
		map[string]any{"role": "assistant", "content": content},
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "ok"},
		}},
	})
	status, _, body = e.post(second)
	content2, _ := readClaudeTurn(t, false, status, body)
	if len(content2) != 1 || content2[0]["text"] != "完成" {
		t.Fatalf("第二轮：%v", content2)
	}
	up1 := upstreamJSON(t, e.models("/responses")[1].Body)
	if asMap(t, asList(t, up1["tools"])[0])["name"] != short ||
		asMap(t, up1["tool_choice"])["name"] != short {
		t.Errorf("第二轮短名：%s", e.models("/responses")[1].Body)
	}
	items := responsesInput(t, e.models("/responses")[1].Body)
	found := false
	for _, it := range items {
		if it["type"] == "function_call" && it["name"] == short {
			found = true
		}
	}
	if !found {
		t.Errorf("历史工具调用没保持短名：%s", e.models("/responses")[1].Body)
	}
}

// TestResponsesDirectToolHistoryUnchanged：Responses 入口直通通用 Responses 上游时不经过配对清理，原物照发。
func TestResponsesDirectToolHistoryUnchanged(t *testing.T) {
	e := newAPIEnv(t, `deepseek: {base_url: "{base}", models: ["deepseek-*"]}`, "",
		apiAccount{id: "ds01", auth: account.AuthAPIKey, format: "responses"})
	in := `{"model":"deepseek-v4-pro","stream":true,"input":[{"type":"function_call_output","call_id":"orphan","output":"x"}]}`
	stream := fakeapi.ResponsesStream("resp_1", "你好")
	e.fa.Push(fakeapi.Reply{Status: 200, Body: stream})
	status, _, body := postResponses(t, e.srv.URL, in)
	if status != 200 || body != stream {
		t.Fatalf("直通回复：%d %s", status, body)
	}
	if got := string(e.models("/responses")[0].Body); got != in {
		t.Errorf("直通请求被改了：\n%s\n要\n%s", got, in)
	}
}
