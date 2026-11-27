package accept_test

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"rosetta/testsupport/claudesse"
	"rosetta/testsupport/fakecodex"
)

// 验收第 1 条：60 个真实抓包都经 rosetta 转成 codex 请求发出，请求体结构对；
// 上游回思考 + 文字 + 工具调用，客户端收到合法的 claude 格式 SSE；第 2 轮带回思考签名，上游收到原样的推理项。
//
// 抓包的模型名换成 claude-opus-4-5，让 model_map（claude-* → gpt-6.1-sol）生效。

// uuidRe 是会话号的形状（照官方 Codex，UUID）。
var uuidRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

const (
	summary = "先看看文件。"
	say     = "我来读文件。"
	args    = `{"file_path":"/tmp/a.go"}`
	answer  = "main.go 是程序入口。"
)

func TestCaptures(t *testing.T) {
	caps := loadCaptures(t)
	e := newEnv(t, envOpt{accounts: []string{"cx01"}})
	keys := map[string]string{} // 抓包里的会话编号 → prompt_cache_key
	for _, c := range caps {
		key := roundTrip(t, e, c)
		sid := sessionOf(c)
		if prev, ok := keys[sid]; ok && prev != key {
			t.Errorf("%s：同一个会话 %s 的 prompt_cache_key 变了", c.Name, sid)
		}
		keys[sid] = key
	}
	if err := distinct(keys); err != "" {
		t.Error(err)
	}
	t.Logf("抓包 %d 个，会话 %d 个，上游请求 %d 个，全部通过", len(caps), len(keys), len(e.responses()))
}

// distinct 查不同会话的 prompt_cache_key 不同。
func distinct(keys map[string]string) string {
	seen := map[string]string{}
	for sid, k := range keys {
		if other, ok := seen[k]; ok {
			return "会话 " + sid + " 和 " + other + " 的 prompt_cache_key 相同"
		}
		seen[k] = sid
	}
	return ""
}

// roundTrip 跑一个抓包的两轮，返回 prompt_cache_key。
func roundTrip(t *testing.T, e *env, c capture) string {
	t.Helper()
	body := clone(t, c.Body)
	body["model"] = "claude-opus-4-5"
	tool := pickTool(body)
	first := fakecodex.Stream("resp_"+c.Name,
		fakecodex.ReasoningItem("rs_"+c.Name, summary, "enc-"+c.Name),
		fakecodex.MessageItem("msg_"+c.Name, say),
		fakecodex.CallItem("fc_"+c.Name, "call_"+c.Name, tool, args))
	e.fc.Push(first, fakecodex.Text("resp2_"+c.Name, answer))
	n := len(e.responses())

	m1 := stream(t, e.post(mustJSON(t, body)))
	checkClient1(t, c.Name, m1, tool)
	req1 := e.responses()[n]
	up1 := upBody(t, req1)
	checkUpstream1(t, c, up1)
	key, _ := up1["prompt_cache_key"].(string)
	if !uuidRe.MatchString(key) || req1.Header.Get("Session-Id") != key {
		t.Fatalf("%s：prompt_cache_key=%q session-id=%q", c.Name, key, req1.Header.Get("Session-Id"))
	}

	msgs := append(body["messages"].([]any),
		map[string]any{"role": "assistant", "content": m1.Content},
		map[string]any{"role": "user", "content": []any{map[string]any{
			"type": "tool_result", "tool_use_id": "call_" + c.Name, "content": "package main"}}})
	body["messages"] = msgs
	m2 := stream(t, e.post(mustJSON(t, body)))
	if len(m2.Content) != 1 || m2.Content[0].Text != answer || m2.StopReason != "end_turn" {
		t.Fatalf("%s 第 2 轮回复：%+v", c.Name, m2)
	}
	up2 := upBody(t, e.responses()[n+1])
	checkUpstream2(t, c.Name, first, tool, up1, up2)
	return key
}

func clone(t *testing.T, m map[string]any) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(mustJSON(t, m), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// pickTool 选上游要调的工具：有 Read 用 Read，否则用第一个工具。
func pickTool(body map[string]any) string {
	tools, _ := body["tools"].([]any)
	first := ""
	for _, x := range tools {
		name, _ := x.(map[string]any)["name"].(string)
		if name == "Read" {
			return name
		}
		if first == "" {
			first = name
		}
	}
	return first
}

// checkClient1：思考块（签名 rs1.responses.）、文字块、工具调用块，停止原因 tool_use。
func checkClient1(t *testing.T, name string, m *claudesse.Message, tool string) {
	t.Helper()
	if len(m.Content) != 3 || m.StopReason != "tool_use" {
		t.Fatalf("%s 第 1 轮应该是思考 + 文字 + 工具调用：%+v", name, m)
	}
	th, tx, tu := m.Content[0], m.Content[1], m.Content[2]
	if th.Type != "thinking" || th.Thinking == nil || *th.Thinking != summary || !strings.HasPrefix(th.Signature, "rs1.responses.") {
		t.Fatalf("%s 思考块：%+v", name, th)
	}
	if tx.Type != "text" || tx.Text != say {
		t.Fatalf("%s 文字块：%+v", name, tx)
	}
	if tu.Type != "tool_use" || tu.ID != "call_"+name || tu.Name != tool || string(tu.Input) != args {
		t.Fatalf("%s 工具调用块：%+v", name, tu)
	}
}

// checkUpstream1 逐个查上游请求体的关键字段。
func checkUpstream1(t *testing.T, c capture, up map[string]any) {
	t.Helper()
	inc, _ := up["include"].([]any)
	switch {
	case up["model"] != "gpt-6.1-sol":
		t.Fatalf("%s model：%v", c.Name, up["model"])
	case up["store"] != false || up["stream"] != true:
		t.Fatalf("%s store=%v stream=%v", c.Name, up["store"], up["stream"])
	case len(inc) != 1 || inc[0] != "reasoning.encrypted_content":
		t.Fatalf("%s include：%v", c.Name, up["include"])
	case officialSystem(up) != systemText(c.Body["system"]):
		t.Fatalf("%s 系统提示（基本指令那条 developer 消息）和系统提示的文字块拼起来不同", c.Name)
	case strings.Contains(officialSystem(up).(string), "x-anthropic-billing-header"):
		t.Fatalf("%s 系统提示里还有计费头", c.Name)
	}
	input := officialItems(up)
	if want := wantInput(c.Body["messages"].([]any)); len(input) != want {
		t.Fatalf("%s 对话应该有 %d 项，实际 %d 项", c.Name, want, len(input))
	}
	checkTools(t, c, officialTools(up))
}

// systemText 是系统提示的文字块用 "\n\n" 连起来（docs/host.md 9.1）。
// 计费头那块（x-anthropic-billing-header 开头）被 Codex 转换器默认删掉，不算。
func systemText(sys any) string {
	if s, ok := sys.(string); ok {
		return s
	}
	var parts []string
	for _, b := range sys.([]any) {
		m := b.(map[string]any)
		if txt, _ := m["text"].(string); m["type"] == "text" && !strings.HasPrefix(txt, "x-anthropic-billing-header:") {
			parts = append(parts, txt)
		}
	}
	return strings.Join(parts, "\n\n")
}

// wantInput 按 docs/host.md 第九节算 input 应有几项：一条消息里连续的文字块算 1 项；
// 思考、工具调用、工具结果各算 1 项。
func wantInput(msgs []any) int {
	n := 0
	for _, x := range msgs {
		content := x.(map[string]any)["content"]
		if _, ok := content.(string); ok {
			n++
			continue
		}
		run := false
		for _, b := range content.([]any) {
			typ := b.(map[string]any)["type"]
			if typ == "text" || typ == "image" || typ == "document" {
				if !run {
					n++
				}
				run = true
				continue
			}
			run = false
			n++
		}
	}
	return n
}

// checkTools：工具个数、名字、顺序和抓包相同，都是 function，带参数结构。
func checkTools(t *testing.T, c capture, tools []any) {
	t.Helper()
	want, _ := c.Body["tools"].([]any)
	if len(tools) != len(want) {
		t.Fatalf("%s tools：%d 个，抓包里 %d 个", c.Name, len(tools), len(want))
	}
	for i, x := range tools {
		tool := x.(map[string]any)
		name := want[i].(map[string]any)["name"]
		if tool["type"] != "function" || tool["name"] != name || tool["parameters"] == nil {
			t.Fatalf("%s tools[%d]：type=%v name=%v，想要 function %v", c.Name, i, tool["type"], tool["name"], name)
		}
	}
}

// checkUpstream2：第 2 轮 input 是第 1 轮的 input 加 4 项：推理项（和上游第 1 轮回的相同；照官方带 rs_ 编号、content 写 null）、
// assistant 文字、工具调用、工具结果。前面的项除了 create_time（用收到请求的时刻，每轮不同）逐项相同；prompt_cache_key 不变。
func checkUpstream2(t *testing.T, name string, first fakecodex.Reply, tool string, up1, up2 map[string]any) {
	t.Helper()
	in1, in2 := up1["input"].([]any), up2["input"].([]any)
	if len(in2) != len(in1)+4 {
		t.Fatalf("%s 第 2 轮 input 应该有 %d 项，实际 %d 项", name, len(in1)+4, len(in2))
	}
	if !reflect.DeepEqual(withoutCreateTime(in1), withoutCreateTime(in2[:len(in1)])) {
		t.Fatalf("%s 第 2 轮 input 的前 %d 项和第 1 轮不同", name, len(in1))
	}
	tail := officialItems(map[string]any{"input": in2[len(in1):]})
	rs := reasoningOut(t, first)
	if got := in2[len(in1)].(map[string]any); got["id"] != rs["id"] || got["content"] != nil {
		t.Fatalf("%s 推理项的编号或 content：%v", name, got)
	}
	delete(rs, "id")
	rs["content"] = nil
	msg := map[string]any{"type": "message", "status": "completed", "role": "assistant", "content": []any{
		map[string]any{"type": "output_text", "text": say, "annotations": []any{}, "logprobs": []any{}}}, "phase": "final_answer"}
	call := map[string]any{"type": "function_call", "status": "completed", "call_id": "call_" + name, "name": tool, "arguments": args}
	out := map[string]any{"type": "function_call_output", "call_id": "call_" + name, "output": "package main"}
	for i, want := range []any{rs, msg, call, out} {
		if !reflect.DeepEqual(tail[i], want) {
			t.Fatalf("%s 第 2 轮 input 新加的第 %d 项：\n%s\n想要：\n%s", name, i, mustJSON(t, tail[i]), mustJSON(t, want))
		}
	}
	if up1["prompt_cache_key"] != up2["prompt_cache_key"] {
		t.Fatalf("%s 两轮的 prompt_cache_key 不同", name)
	}
}

// withoutCreateTime 是 input 各项去掉 create_time 的副本。
func withoutCreateTime(in []any) []any {
	out := make([]any, len(in))
	for i, it := range in {
		x := map[string]any{}
		for k, v := range it.(map[string]any) {
			x[k] = v
		}
		if md, ok := x["internal_chat_message_metadata_passthrough"].(map[string]any); ok {
			c := map[string]any{}
			for k, v := range md {
				if k != "create_time" {
					c[k] = v
				}
			}
			x["internal_chat_message_metadata_passthrough"] = c
		}
		out[i] = x
	}
	return out
}

// reasoningOut 取上游回的推理项（output_item.done 里的 item）。
func reasoningOut(t *testing.T, rep fakecodex.Reply) map[string]any {
	t.Helper()
	for _, ev := range rep.Events {
		if ev.Name != "response.output_item.done" {
			continue
		}
		var d struct{ Item map[string]any }
		if err := json.Unmarshal([]byte(ev.Data), &d); err != nil {
			t.Fatal(err)
		}
		if d.Item["type"] == "reasoning" {
			return d.Item
		}
	}
	t.Fatal("上游回复里没有推理项")
	return nil
}

// sessionOf 取抓包 metadata.user_id 里的 session_id。
func sessionOf(c capture) string {
	md, _ := c.Body["metadata"].(map[string]any)
	uid, _ := md["user_id"].(string)
	var v struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal([]byte(uid), &v)
	return v.SessionID
}

// 工具名超过 64 个字符（抓包里最长 36 个，走不到这条路，用合成请求补）：上游收到短名，客户端看到原名；
// 下一轮历史里的 tool_use 用原名带回，上游收到同一个短名。
func TestLongToolName(t *testing.T) {
	long := "mcp__" + strings.Repeat("very_long_server_name_", 3) + "__fetch_everything_now"
	tools := []any{map[string]any{"name": long, "description": "长名字的工具",
		"input_schema": map[string]any{"type": "object", "properties": map[string]any{}}}}
	body := map[string]any{"model": "claude-sonnet-4-5", "max_tokens": 100, "stream": true, "tools": tools,
		"messages": []any{map[string]any{"role": "user", "content": "调一下"}}}
	e := newEnv(t, envOpt{accounts: []string{"cx01"}})
	e.fc.Push(fakecodex.Text("resp_0", "先不调。"))
	stream(t, e.post(mustJSON(t, body)))
	shortName, _ := officialTools(upBody(t, e.responses()[0]))[0].(map[string]any)["name"].(string)
	if len(long) <= 64 || len(shortName) > 64 || shortName == long {
		t.Fatalf("原名 %d 个字符，上游收到 %q", len(long), shortName)
	}

	e.fc.Push(fakecodex.ToolCall("resp_1", "call_1", shortName, `{}`), fakecodex.Text("resp_2", "调完了。"))
	m := stream(t, e.post(mustJSON(t, body)))
	if len(m.Content) != 1 || m.Content[0].Name != long {
		t.Fatalf("客户端应该看到原名：%+v", m.Content)
	}
	body["messages"] = append(body["messages"].([]any),
		map[string]any{"role": "assistant", "content": m.Content},
		map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "call_1", "content": "ok"}}})
	stream(t, e.post(mustJSON(t, body)))
	in := officialItems(upBody(t, e.responses()[2]))
	if call := in[1].(map[string]any); call["type"] != "function_call" || call["name"] != shortName {
		t.Fatalf("历史里的工具调用：%v，想要短名 %s", call, shortName)
	}
	t.Logf("原名 %d 个字符 → 上游短名 %q（%d 个字符）", len(long), shortName, len(shortName))
}
