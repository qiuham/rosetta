package ir

import "testing"

func call(id string) Block {
	return Block{Kind: KindToolUse, ToolUse: &ToolUse{ID: id, Name: "f", Input: []byte(`{}`)}}
}

func result(id string) Block {
	return Block{Kind: KindToolResult, ToolResult: &ToolResult{ToolUseID: id}}
}

func TestPairToolsBasicAndParallel(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Blocks: []Block{{Kind: KindText, Text: S("q")}}},
		{Role: RoleAssistant, Blocks: []Block{call("a"), call("b")}},
		{Role: RoleUser, Blocks: []Block{result("b"), result("a")}},
	}
	p := PairTools(msgs)
	if len(p.Pairs) != 2 || len(p.DropCalls) != 0 || len(p.DropResults) != 0 {
		t.Fatalf("配对：%+v", p)
	}
	if p.ByCall[ToolPos{1, 0}] != (ToolPos{2, 1}) || p.ByCall[ToolPos{1, 1}] != (ToolPos{2, 0}) {
		t.Fatalf("配对结果：%+v", p.Pairs)
	}
	if p.ByResult[ToolPos{2, 0}] != (ToolPos{1, 1}) || p.ByResult[ToolPos{2, 1}] != (ToolPos{1, 0}) {
		t.Fatalf("反向配对：%+v", p.Pairs)
	}
}

func TestPairToolsDropsAndCrossRound(t *testing.T) {
	msgs := []Message{
		{Role: RoleUser, Blocks: []Block{result("early"), result(""), {Kind: KindToolResult}}},
		{Role: RoleAssistant, Blocks: []Block{call("a"), call("a"), call("missing"), call(""), {Kind: KindToolUse}, call("dup")}},
		{Role: RoleUser, Blocks: []Block{result("a"), result("a"), result("dup")}},
		{Role: RoleAssistant, Blocks: []Block{call("a")}},
		{Role: RoleUser, Blocks: []Block{result("a")}},
	}
	p := PairTools(msgs)
	if len(p.Pairs) != 3 {
		t.Fatalf("应该配上 3 对：%+v", p.Pairs)
	}
	if p.ByCall[ToolPos{1, 0}] != (ToolPos{2, 0}) || p.ByCall[ToolPos{3, 0}] != (ToolPos{4, 0}) {
		t.Fatalf("跨轮配对：%+v", p.Pairs)
	}
	if p.ByCall[ToolPos{1, 5}] != (ToolPos{2, 2}) {
		t.Fatalf("最后的调用应配到 dup 结果：%+v", p.Pairs)
	}
	// early 结果在调用前；空结果；重复结果（第二个 a）；重复编号调用（第二个 a）；没有结果；空编号；缺内容调用。
	if len(p.DropResults) != 4 {
		t.Fatalf("结果丢弃 %d 个：%+v", len(p.DropResults), p.DropResults)
	}
	if len(p.DropCalls) != 4 {
		t.Fatalf("调用丢弃 %d 个：%+v", len(p.DropCalls), p.DropCalls)
	}
}

func TestPairToolsDuplicateWithoutResult(t *testing.T) {
	msgs := []Message{{Role: RoleAssistant, Blocks: []Block{call("a"), call("a")}}}
	p := PairTools(msgs)
	if len(p.Pairs) != 0 || len(p.DropCalls) != 2 {
		t.Fatalf("配对=%+v 丢弃=%+v", p.Pairs, p.DropCalls)
	}
	if p.DropCalls[0].Pos != (ToolPos{Msg: 0, Block: 0}) || p.DropCalls[0].Problem != ToolCallNoResult ||
		p.DropCalls[1].Pos != (ToolPos{Msg: 0, Block: 1}) || p.DropCalls[1].Problem != ToolCallDuplicateID {
		t.Fatalf("丢弃分类：%+v", p.DropCalls)
	}
}

func TestPairToolsNextCallTruncates(t *testing.T) {
	msgs := []Message{
		{Role: RoleAssistant, Blocks: []Block{call("a")}},
		{Role: RoleAssistant, Blocks: []Block{call("a")}},
		{Role: RoleUser, Blocks: []Block{result("a")}},
	}
	p := PairTools(msgs)
	if len(p.Pairs) != 1 || p.Pairs[0].Call != (ToolPos{Msg: 1, Block: 0}) || p.Pairs[0].Result != (ToolPos{Msg: 2, Block: 0}) {
		t.Fatalf("后一轮调用才该配上：%+v", p.Pairs)
	}
	if len(p.DropCalls) != 1 || p.DropCalls[0].Pos != (ToolPos{Msg: 0, Block: 0}) || p.DropCalls[0].Problem != ToolCallNoResult {
		t.Fatalf("前一轮调用该被截断：%+v", p.DropCalls)
	}
}
