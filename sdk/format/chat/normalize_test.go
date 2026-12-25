package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/sdk/llm/ir"
)

func encodeChatBody(t *testing.T, r *ir.Request, opts EncodeOptions) (map[string]any, []map[string]any, ir.Dropped) {
	t.Helper()
	body, drops, err := Codec{}.encodeRequest(r, opts)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("请求体不是 JSON：%v\n%s", err, body)
	}
	raw, _ := obj["messages"].([]any)
	msgs := make([]map[string]any, 0, len(raw))
	for _, m := range raw {
		mm, ok := m.(map[string]any)
		if !ok {
			t.Fatalf("消息不是对象：%#v", m)
		}
		msgs = append(msgs, mm)
	}
	return obj, msgs, drops
}

func textBlock(s string) ir.Block  { return ir.Block{Kind: ir.KindText, Text: ir.S(s)} }
func thinkBlock(s string) ir.Block { return ir.Block{Kind: ir.KindThinking, Text: ir.S(s)} }
func callBlock(id, name, input string) ir.Block {
	return ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: id, Name: name, Input: json.RawMessage(input)}}
}
func resultBlock(id string, blocks ...ir.Block) ir.Block {
	return ir.Block{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: id, Content: blocks}}
}
func errResultBlock(id string, blocks ...ir.Block) ir.Block {
	return ir.Block{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: id, Content: blocks, IsError: true}}
}

func TestReasoningPassback(t *testing.T) {
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("q1")}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{thinkBlock("普通轮思考"), textBlock("a1")}},
		{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("q2")}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{thinkBlock("工具轮思考"), callBlock("c1", "f", `{}`)}},
		{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("c1", textBlock("ok"))}},
	}}
	cases := []struct {
		name     string
		passback string
		want     []string
	}{
		{"tool_calls", ReasoningToolCalls, []string{"", "工具轮思考"}},
		{"always", ReasoningAlways, []string{"普通轮思考", "工具轮思考"}},
		{"never", ReasoningNever, []string{"", ""}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: c.passback})
			var got []string
			for _, m := range msgs {
				if m["role"] != "assistant" {
					continue
				}
				s, _ := m["reasoning_content"].(string)
				got = append(got, s)
			}
			if len(got) != len(c.want) {
				t.Fatalf("assistant 条数：%v，要 %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Errorf("第 %d 条 reasoning_content=%q，要 %q", i, got[i], c.want[i])
				}
			}
		})
	}
}

func TestToolPairingAndMedia(t *testing.T) {
	img := ir.Block{Kind: ir.KindImage, Media: &ir.Media{MediaType: "image/png", Data: ir.S("AAAA")}}
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("q")}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("a", "fa", `{}`), callBlock("b", "fb", `{}`)}},
		{Role: ir.RoleUser, Blocks: []ir.Block{
			resultBlock("b", textBlock("B结果"), img),
			resultBlock("a", textBlock("A结果")),
			textBlock("后面的话"),
		}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("orphan", "fc", `{}`)}},
		{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("nope", textBlock("孤儿"))}},
	}}
	_, msgs, drops := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
	// user q, assistant, tool a, tool b, user media/tail
	if len(msgs) != 5 {
		t.Fatalf("消息条数 %d：%#v", len(msgs), msgs)
	}
	if msgs[2]["role"] != "tool" || msgs[2]["tool_call_id"] != "a" || msgs[2]["content"] != "A结果" {
		t.Errorf("第一条 tool 消息：%#v", msgs[2])
	}
	if msgs[3]["role"] != "tool" || msgs[3]["tool_call_id"] != "b" || msgs[3]["content"] != "B结果\n[Tool output media moved to the following user message]" {
		t.Errorf("第二条 tool 消息：%#v", msgs[3])
	}
	parts, _ := msgs[4]["content"].([]any)
	if msgs[4]["role"] != "user" || len(parts) != 3 {
		t.Fatalf("媒体和后续文字要合成一条 user：%#v", msgs[4])
	}
	first := parts[0].(map[string]any)
	if first["text"] != "[Tool output media for call b]" {
		t.Errorf("媒体标记：%#v", first)
	}
	if parts[2].(map[string]any)["text"] != "后面的话" {
		t.Errorf("后续文字：%#v", parts[2])
	}
	if len(drops) != 2 {
		t.Fatalf("应丢弃悬空调用和孤儿结果：%+v", drops)
	}
}

func TestErrorAndEmptyToolResults(t *testing.T) {
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("e", "f", `{}`), callBlock("z", "f", `{}`)}},
		{Role: ir.RoleUser, Blocks: []ir.Block{
			errResultBlock("e", textBlock("坏了")),
			resultBlock("z"),
		}},
	}}
	_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if len(msgs) != 3 {
		t.Fatalf("消息：%#v", msgs)
	}
	if msgs[1]["content"] != "Error: 坏了" || msgs[2]["content"] != "" {
		t.Errorf("工具结果：%q / %q", msgs[1]["content"], msgs[2]["content"])
	}
	// 空结果标成错误时写 Error: 占位，不写空串。
	r2 := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("e", "f", `{}`)}},
		{Role: ir.RoleUser, Blocks: []ir.Block{errResultBlock("e")}},
	}}
	_, msgs2, _ := encodeChatBody(t, r2, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if msgs2[1]["content"] != "Error:" {
		t.Errorf("空错误结果：%q", msgs2[1]["content"])
	}
}

func TestThinkingJoinedAndEmptyThinkingOmitted(t *testing.T) {
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{
			thinkBlock("甲"), thinkBlock(""), thinkBlock("乙"), callBlock("c", "f", `{}`),
		}},
		{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("c", textBlock("ok"))}},
	}}
	_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if msgs[0]["reasoning_content"] != "甲\n乙" {
		t.Errorf("思考连接：%q", msgs[0]["reasoning_content"])
	}
	r2 := &ir.Request{Messages: []ir.Message{{Role: ir.RoleAssistant, Blocks: []ir.Block{thinkBlock(""), textBlock("hi")}}}}
	_, msgs2, _ := encodeChatBody(t, r2, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if _, ok := msgs2[0]["reasoning_content"]; ok {
		t.Errorf("空思考不该写：%#v", msgs2[0])
	}
}

func TestToolChoiceVisibilityAndTools(t *testing.T) {
	r := &ir.Request{
		Messages:   []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("q")}}},
		Tools:      []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{"type":"object","properties":null}`)}},
		ToolChoice: ir.ToolChoice{Mode: "tool", Name: "missing"},
	}
	body, _, drops := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
	if _, ok := body["tool_choice"]; ok {
		t.Errorf("指向不存在工具的 tool_choice 不该写")
	}
	tools := body["tools"].([]any)
	params := tools[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
	if params["type"] != "object" || params["properties"] == nil {
		t.Errorf("parameters 没整理：%#v", params)
	}
	if len(drops) != 1 || drops[0].Path != "tool_choice" {
		t.Errorf("丢弃清单：%+v", drops)
	}

	empty := &ir.Request{
		Messages:      []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("q")}}},
		ToolChoice:    ir.ToolChoice{Mode: "auto"},
		ParallelTools: ptrBool(true),
	}
	body2, _, drops2 := encodeChatBody(t, empty, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
	if _, ok := body2["tool_choice"]; ok {
		t.Errorf("没工具时不该写 tool_choice")
	}
	if _, ok := body2["parallel_tool_calls"]; ok {
		t.Errorf("没工具时不该写 parallel_tool_calls")
	}
	if len(drops2) != 1 {
		t.Errorf("丢弃清单：%+v", drops2)
	}
}

func ptrBool(v bool) *bool { return &v }

func TestHostContentStaysInOrder(t *testing.T) {
	t.Run("晚到的结果不提前宿主里的用户指令", func(t *testing.T) {
		r := &ir.Request{Messages: []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("q")}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("a", "f", `{}`)}},
			{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("先暂停")}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{textBlock("已暂停")}},
			{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("a", textBlock("结果")), textBlock("现在继续")}},
		}}
		_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
		var got []string
		for _, m := range msgs {
			role := m["role"].(string)
			got = append(got, role+":"+contentText(m))
		}
		want := []string{"user:q", "assistant:", "tool:结果", "user:先暂停", "assistant:已暂停", "user:现在继续"}
		if !slicesEqual(got, want) {
			t.Fatalf("消息顺序：%v\n要 %v", got, want)
		}
	})
	t.Run("连续 assistant 共享宿主只消费一次", func(t *testing.T) {
		r := &ir.Request{Messages: []ir.Message{
			{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("a", "f", `{}`)}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("b", "f", `{}`)}},
			{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("a", textBlock("A")), resultBlock("b", textBlock("B")), textBlock("总结")}},
		}}
		_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
		var got []string
		for _, m := range msgs {
			got = append(got, m["role"].(string)+":"+contentText(m))
		}
		want := []string{"assistant:", "tool:A", "assistant:", "tool:B", "user:总结"}
		if !slicesEqual(got, want) {
			t.Fatalf("消息顺序：%v\n要 %v", got, want)
		}
	})
	t.Run("宿主前有普通 user 消息时不跨越提前", func(t *testing.T) {
		r := &ir.Request{Messages: []ir.Message{
			{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("a", "f", `{}`)}},
			{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("第一句")}},
			{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("a", textBlock("A")), textBlock("第二句")}},
		}}
		_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
		var got []string
		for _, m := range msgs {
			got = append(got, m["role"].(string)+":"+contentText(m))
		}
		want := []string{"assistant:", "tool:A", "user:第一句", "user:第二句"}
		if !slicesEqual(got, want) {
			t.Fatalf("消息顺序：%v\n要 %v", got, want)
		}
	})
	t.Run("分散宿主保持原消息顺序", func(t *testing.T) {
		r := &ir.Request{Messages: []ir.Message{
			{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("a", "f", `{}`), callBlock("b", "f", `{}`)}},
			{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("b", textBlock("B")), textBlock("第一句")}},
			{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("a", textBlock("A")), textBlock("第二句")}},
		}}
		_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
		if len(msgs) != 4 || msgs[3]["role"] != "user" {
			t.Fatalf("消息：%v", msgs)
		}
		parts := msgs[3]["content"].([]any)
		if len(parts) != 2 || parts[0].(map[string]any)["text"] != "第一句" || parts[1].(map[string]any)["text"] != "第二句" {
			t.Fatalf("宿主文字顺序：%v", parts)
		}
	})
}

func contentText(m map[string]any) string {
	switch v := m["content"].(type) {
	case string:
		return v
	case nil:
		return ""
	case []any:
		if len(v) == 1 {
			if x, ok := v[0].(map[string]any); ok {
				if s, ok := x["text"].(string); ok {
					return s
				}
			}
		}
		return "[array]"
	default:
		return ""
	}
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestPureMediaAndEmptyMessages(t *testing.T) {
	img := ir.Block{Kind: ir.KindImage, Media: &ir.Media{MediaType: "image/png", Data: ir.S("AAAA")}}
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("a", "f", `{}`), callBlock("b", "f", `{}`)}},
		{Role: ir.RoleUser, Blocks: []ir.Block{
			resultBlock("a", img),
			{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "b", IsError: true, Content: []ir.Block{img}}},
		}},
		{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("")}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{thinkBlock("")}},
	}}
	_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if len(msgs) != 4 {
		t.Fatalf("消息：%v", msgs)
	}
	if msgs[1]["content"] != toolMediaMovedMarker {
		t.Errorf("纯媒体结果占位：%q", msgs[1]["content"])
	}
	if msgs[2]["content"] != "Error: "+toolMediaMovedMarker {
		t.Errorf("纯媒体错误结果占位：%q", msgs[2]["content"])
	}
	// 媒体 user 消息同时带两个标记和两张图。
	parts := msgs[3]["content"].([]any)
	if len(parts) != 4 {
		t.Errorf("媒体 user 消息：%v", parts)
	}
	// 空文本/空思考不写出 content:[]。
	r2 := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{textBlock("")}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{thinkBlock(""), textBlock("答")}},
	}}
	obj, _, _ := encodeChatBody(t, r2, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if strings.Contains(string(mustJSONChat(t, obj)), `"content":[]`) {
		t.Fatalf("写出了空 content 数组：%v", obj)
	}
}

func mustJSONChat(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestHistoricalToolKeptAndPublicEncodeAlways(t *testing.T) {
	// 历史里的工具调用不因为本轮 tools 没列出就删除。
	r := &ir.Request{
		Tools: []ir.Tool{{Kind: ir.ToolFunction, Name: "current", Schema: json.RawMessage(`{"type":"object"}`)}},
		Messages: []ir.Message{
			{Role: ir.RoleAssistant, Blocks: []ir.Block{callBlock("old", "ghost", `{}`)}},
			{Role: ir.RoleUser, Blocks: []ir.Block{resultBlock("old", textBlock("ok"))}},
		},
	}
	_, msgs, _ := encodeChatBody(t, r, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
	if len(msgs) != 2 || msgs[0]["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["name"] != "ghost" {
		t.Fatalf("历史工具调用被删或改名：%v", msgs)
	}
	// 唯一调用是悬空的时候，默认 tool_calls 不回传思考，字段不出现。
	r2 := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{thinkBlock("不能回传"), callBlock("dangling", "f", `{}`), textBlock("答")}},
	}}
	_, msgs2, _ := encodeChatBody(t, r2, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningToolCalls})
	if len(msgs2) != 1 {
		t.Fatalf("消息：%v", msgs2)
	}
	if _, ok := msgs2[0]["reasoning_content"]; ok {
		t.Errorf("悬空调用不该回传思考：%v", msgs2[0])
	}
	// 旧的公开入口始终回传思考。
	r3 := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{thinkBlock("想"), textBlock("答")}},
	}}
	body, _, err := Codec{}.EncodeRequest(r3, EncodeOptions{MaxToolName: 64, ReasoningPassback: ReasoningAlways})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"reasoning_content":"想"`) {
		t.Errorf("公开入口应回传思考：%s", body)
	}
}
