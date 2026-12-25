package responses

import (
	"bytes"
	"encoding/json"
	"testing"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

func encodeResponses(t *testing.T, r *ir.Request) (map[string]any, ir.Dropped) {
	t.Helper()
	body, drops, err := Codec{}.encodeRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("请求体不是 JSON：%v\n%s", err, body)
	}
	return obj, drops
}

func inputItems(t *testing.T, obj map[string]any) []map[string]any {
	t.Helper()
	list, _ := obj["input"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, x := range list {
		m, _ := x.(map[string]any)
		out = append(out, m)
	}
	return out
}

func asList(t *testing.T, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("不是数组：%#v", v)
	}
	return l
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("不是对象：%#v", v)
	}
	return m
}

func hasTextPart(item map[string]any, want string) bool {
	parts, _ := item["content"].([]any)
	for _, p := range parts {
		m, _ := p.(map[string]any)
		if m["text"] == want {
			return true
		}
	}
	return false
}

func hasDrop(drops ir.Dropped, path, what string) bool {
	for _, d := range drops {
		if d.Path == path && d.What == what {
			return true
		}
	}
	return false
}

func rtext(s string) ir.Block { return ir.Block{Kind: ir.KindText, Text: ir.S(s)} }
func rcall(id, name string) ir.Block {
	return ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: id, Name: name, Input: json.RawMessage(`{}`)}}
}
func rresult(id string, blocks ...ir.Block) ir.Block {
	return ir.Block{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: id, Content: blocks}}
}

func TestResponsesToolPairFiltering(t *testing.T) {
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{rtext("q")}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{
			rtext("答"),
			rcall("c1", "f"),
			rcall("missing", "f"),
			rcall("c1", "f"),
		}},
		{Role: ir.RoleUser, Blocks: []ir.Block{
			rresult("c1", rtext("ok")),
			rresult("orphan", rtext("x")),
			rtext("后面的话"),
		}},
		// 同一个 ID 可以跨轮再用。
		{Role: ir.RoleAssistant, Blocks: []ir.Block{rcall("c1", "f")}},
		{Role: ir.RoleUser, Blocks: []ir.Block{rresult("c1", rtext("再一轮"))}},
	}}
	obj, drops := encodeResponses(t, r)
	items := inputItems(t, obj)
	var calls, outputs int
	for _, it := range items {
		switch it["type"] {
		case "function_call":
			calls++
			if it["call_id"] != "c1" {
				t.Errorf("留下的调用：%#v", it)
			}
		case "function_call_output":
			outputs++
			if it["call_id"] != "c1" {
				t.Errorf("留下的结果：%#v", it)
			}
		}
	}
	if calls != 2 || outputs != 2 {
		t.Fatalf("调用 %d 个、结果 %d 个，要各 2 个：%#v", calls, outputs, items)
	}
	if !hasDrop(drops, "messages[1].blocks[2]", "tool_use") ||
		!hasDrop(drops, "messages[1].blocks[3]", "tool_use") ||
		!hasDrop(drops, "messages[2].blocks[1]", "tool_result") {
		t.Errorf("丢弃清单：%+v", drops)
	}
	// 后面的普通文字仍保留，并且仍在孤儿结果之后、下一轮工具调用之前。
	tailAt, nextCallAt := -1, -1
	seenCall := 0
	for i, it := range items {
		if it["type"] == "message" && it["role"] == "user" && hasTextPart(it, "后面的话") {
			tailAt = i
		}
		if it["type"] == "function_call" && it["call_id"] == "c1" {
			seenCall++
			if seenCall == 2 {
				nextCallAt = i
			}
		}
	}
	if tailAt < 0 || nextCallAt < 0 || tailAt >= nextCallAt {
		t.Errorf("后面的文字位置不对（tail=%d nextCall=%d）：%v", tailAt, nextCallAt, items)
	}
	last := items[len(items)-1]
	if last["type"] != "function_call_output" || last["output"] != "再一轮" {
		t.Errorf("最后一项：%#v", last)
	}
}

func TestResponsesToolResultMediaAndError(t *testing.T) {
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{rcall("c", "f")}},
		{Role: ir.RoleUser, Blocks: []ir.Block{
			{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "c", IsError: true, Content: []ir.Block{
				rtext("坏了"), {Kind: ir.KindImage, Media: &ir.Media{MediaType: "image/png", Data: ir.S("AAAA")}},
			}}},
		}},
	}}
	obj, drops := encodeResponses(t, r)
	items := inputItems(t, obj)
	out := items[1]["output"].([]any)
	text := out[0].(map[string]any)
	if text["type"] != "input_text" || text["text"] != "Error: 坏了" {
		t.Errorf("错误前缀：%#v", text)
	}
	if out[1].(map[string]any)["type"] != "input_image" {
		t.Errorf("媒体保留：%#v", out)
	}
	routine := false
	for _, d := range drops {
		if d.What == "tool_result.is_error" && d.Routine {
			routine = true
		}
	}
	if !routine {
		t.Errorf("is_error 改写要记一条 routine 丢弃：%+v", drops)
	}
}

func TestResponsesThinkingSignatures(t *testing.T) {
	other := json.RawMessage(`"` + string(ir.AcctTag("other")) + `"`)
	think := func(known map[string]json.RawMessage, model string) ir.Block {
		return ir.Block{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{
			llm.FormatResponses: {Model: model, Known: known},
		}}
	}
	r := &ir.Request{
		Model:   "m",
		Account: "acct1",
		Messages: []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{rtext("q")}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				think(map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"rs1.abc"`)}, "m"),
				think(map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"rs1.old"`)}, "old-model"),
				think(map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"rs1.acct"`), "acct": other}, "m"),
				{Kind: ir.KindThinking, Text: ir.S("无签名")},
				rtext("答"),
			}},
		},
	}
	obj, drops := encodeResponses(t, r)
	items := inputItems(t, obj)
	var reasoning []map[string]any
	for _, it := range items {
		if it["type"] == "reasoning" {
			reasoning = append(reasoning, it)
		}
	}
	if len(reasoning) != 1 || reasoning[0]["encrypted_content"] != "rs1.abc" {
		t.Fatalf("只该留下同模型、同账号、带签名的思考：%#v", reasoning)
	}
	if len(drops) != 3 {
		t.Errorf("其余三块要记丢弃：%+v", drops)
	}
	for _, d := range drops {
		if d.What != "thinking.signature" {
			t.Errorf("丢弃类型：%+v", d)
		}
	}
}

func TestResponsesToolChoiceVisibility(t *testing.T) {
	base := func(choice ir.ToolChoice) *ir.Request {
		return &ir.Request{
			Model:      "m",
			Messages:   []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{rtext("q")}}},
			Tools:      []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{"type":"object"}`)}},
			ToolChoice: choice,
		}
	}
	obj, drops := encodeResponses(t, base(ir.ToolChoice{Mode: "tool", Name: "f"}))
	if _, ok := obj["tool_choice"].(map[string]any); !ok || len(drops) != 0 {
		t.Errorf("存在工具要正常写 tool_choice：%#v %+v", obj["tool_choice"], drops)
	}
	obj, drops = encodeResponses(t, base(ir.ToolChoice{Mode: "tool", Name: "missing"}))
	if _, ok := obj["tool_choice"]; ok {
		t.Errorf("不存在的工具不该写 tool_choice：%#v", obj["tool_choice"])
	}
	if len(drops) != 1 || drops[0].Path != "tool_choice" {
		t.Errorf("丢弃清单：%+v", drops)
	}
	obj, drops = encodeResponses(t, base(ir.ToolChoice{Mode: "any"}))
	if obj["tool_choice"] != "required" || len(drops) != 0 {
		t.Errorf("any 转 required：%#v %+v", obj["tool_choice"], drops)
	}
	// 不支持的 opaque 工具不算可见：只有它时整张工具表都不写，和 Claude 一样不额外记 tool_choice。
	r := base(ir.ToolChoice{Mode: "tool", Name: "hidden"})
	r.Tools = []ir.Tool{{Kind: ir.ToolOpaque, Name: "hidden"}}
	obj, drops = encodeResponses(t, r)
	if _, ok := obj["tool_choice"]; ok || len(drops) != 1 || drops[0].What != "tool.opaque" {
		t.Errorf("隐藏工具：%#v %+v", obj["tool_choice"], drops)
	}
	// 有可见工具但 tool_choice 指向隐藏工具：不写悬空 tool_choice，并记丢弃。
	r = base(ir.ToolChoice{Mode: "tool", Name: "hidden"})
	r.Tools = append(r.Tools, ir.Tool{Kind: ir.ToolOpaque, Name: "hidden"})
	obj, drops = encodeResponses(t, r)
	if _, ok := obj["tool_choice"]; ok || len(drops) != 2 || !hasDrop(drops, "tool_choice", "tool_choice") {
		t.Errorf("指向隐藏工具的 tool_choice：%#v %+v", obj["tool_choice"], drops)
	}
}

func TestResponsesPairFilteringPreservesRequestBytesOrder(t *testing.T) {
	// 过滤后请求仍是合法 JSON，且不会出现悬空的 function_call_output。
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{rresult("x", rtext("孤儿"))}},
	}}
	body, drops, err := Codec{}.encodeRequest(r)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(body) || bytes.Contains(body, []byte("function_call_output")) {
		t.Errorf("孤儿结果没删掉：%s", body)
	}
	if !hasDrop(drops, "messages[0].blocks[0]", "tool_result") {
		t.Errorf("丢弃清单：%+v", drops)
	}
}

func TestResponsesMisplacedToolBlocks(t *testing.T) {
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{
			{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "u", Name: "f", Input: json.RawMessage(`{}`)}},
			rtext("u"),
		}},
		{Role: ir.RoleAssistant, Blocks: []ir.Block{
			rtext("a"),
			rresult("r", rtext("x")),
		}},
		{Role: ir.RoleUser, Blocks: []ir.Block{rtext("tail")}},
	}}
	obj, drops := encodeResponses(t, r)
	for _, it := range inputItems(t, obj) {
		if it["type"] == "function_call" || it["type"] == "function_call_output" {
			t.Errorf("错位角色的工具块不该发上游：%#v", it)
		}
	}
	if !hasDrop(drops, "messages[0].blocks[0]", "tool_use") || !hasDrop(drops, "messages[1].blocks[1]", "tool_result") {
		t.Errorf("丢弃清单：%+v", drops)
	}
	for _, d := range drops {
		if d.What == "tool_use" && d.Reason != "tool_use 只能出现在 assistant 消息里" {
			t.Errorf("错位角色原因：%+v", d)
		}
		if d.What == "tool_result" && d.Reason != "tool_result 只能出现在 user 消息里" {
			t.Errorf("错位角色原因：%+v", d)
		}
	}
}

func TestResponsesOpaqueToolChoiceNotFunction(t *testing.T) {
	custom := ir.Tool{
		Kind: ir.ToolOpaque, Name: "apply_patch",
		Ext: ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
			"type": json.RawMessage(`"custom"`), "name": json.RawMessage(`"apply_patch"`),
		}}},
	}
	r := &ir.Request{
		Model:      "m",
		Messages:   []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{rtext("q")}}},
		Tools:      []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{"type":"object"}`)}, custom},
		ToolChoice: ir.ToolChoice{Mode: "tool", Name: "apply_patch"},
	}
	obj, drops := encodeResponses(t, r)
	if _, ok := obj["tool_choice"]; ok {
		t.Errorf("原生 custom 工具不该写成 function tool_choice：%#v", obj["tool_choice"])
	}
	if len(asList(t, obj["tools"])) != 2 {
		t.Errorf("工具表：%#v", obj["tools"])
	}
	if !hasDrop(drops, "tool_choice", "tool_choice") {
		t.Errorf("丢弃清单：%+v", drops)
	}
}

func TestResponsesPureMediaAndEmptyErrorOutput(t *testing.T) {
	img := ir.Block{Kind: ir.KindImage, Media: &ir.Media{MediaType: "image/png", Data: ir.S("AAAA")}}
	r := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{rcall("c", "f")}},
		{Role: ir.RoleUser, Blocks: []ir.Block{
			{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "c", IsError: true, Content: []ir.Block{img}}},
		}},
	}}
	obj, _ := encodeResponses(t, r)
	out := asList(t, inputItems(t, obj)[1]["output"])
	if len(out) != 2 || asMap(t, out[0])["type"] != "input_text" || asMap(t, out[0])["text"] != "Error:" ||
		asMap(t, out[1])["type"] != "input_image" {
		t.Errorf("纯媒体错误输出：%#v", out)
	}
	r2 := &ir.Request{Messages: []ir.Message{
		{Role: ir.RoleAssistant, Blocks: []ir.Block{rcall("c", "f")}},
		{Role: ir.RoleUser, Blocks: []ir.Block{
			{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "c", IsError: true, Content: []ir.Block{rtext(""), rtext("boom")}}},
		}},
	}}
	obj2, _ := encodeResponses(t, r2)
	if got := inputItems(t, obj2)[1]["output"]; got != "Error: boom" {
		t.Errorf("空文本+错误应写成字符串：%#v", got)
	}
}
