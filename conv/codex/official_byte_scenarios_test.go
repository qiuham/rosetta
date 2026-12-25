package codex

import (
	"encoding/json"
	"strings"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// codexByteRequest 是 Codex 官方组装字节回归的固定输入。每个场景都返回新的请求副本，
// 因为 officialRequest 会改 r.ToolNames。
func codexByteRequest(name string) *ir.Request {
	base := func() *ir.Request {
		return &ir.Request{
			Model:           "gpt-6.1-sol",
			Account:         "acct1",
			UpstreamSession: "sess-fixed",
			Messages:        []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}},
		}
	}
	shellTool := ir.Tool{Kind: ir.ToolFunction, Name: "shell", Description: ir.S("run"),
		Schema: json.RawMessage(`{"$schema":"http://x","type":"object","properties":{"cmd":{"type":"string","pattern":"^\\p{L}+$"},"xs":{"type":"array","uniqueItems":true,"items":{"type":"string"}}}}`)}
	thinking := func(id, enc string) ir.Block {
		known := map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"` + enc + `"`)}
		if id != "" {
			known["id"] = json.RawMessage(`"` + id + `"`)
		}
		return ir.Block{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{
			llm.FormatResponses: {Model: "gpt-6.1-sol", Known: known},
		}}
	}
	switch name {
	case "base":
		r := base()
		r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys fixed")}}
		r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "max"}
		r.Tools = []ir.Tool{shellTool, {Kind: ir.ToolFunction, Name: "empty", Schema: json.RawMessage(`{}`)}}
		r.Messages = []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				thinking("rs_fixed", "rs1.fixed"),
				{Kind: ir.KindText, Text: ir.S("答")},
				{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "call_1", Name: "shell", Input: json.RawMessage(`{"cmd":"ls"}`)}},
			}},
			{Role: ir.RoleUser, Blocks: []ir.Block{
				{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "call_1", Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}}},
			}},
		}
		return r
	case "long_names", "keep_names", "keep_names_tool_choice":
		long := strings.Repeat("t", 70)
		r := base()
		r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys fixed")}}
		r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}
		r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: long, Description: ir.S("long"), Schema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`)}}
		if name == "long_names" || name == "keep_names_tool_choice" {
			r.ToolChoice = ir.ToolChoice{Mode: "tool", Name: long}
		}
		r.Messages = []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "call_1", Name: long, Input: json.RawMessage(`{"x":"a"}`)}},
			}},
			{Role: ir.RoleUser, Blocks: []ir.Block{
				{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "call_1", Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}}},
			}},
		}
		return r
	case "plain_sampling":
		r := base()
		r.MaxTokens = 100
		temp, top := 0.5, 0.9
		r.Sampling = ir.Sampling{Temperature: &temp, TopP: &top, Stop: []string{"x"}}
		return r
	case "output_format_off":
		r := base()
		r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys fixed")}}
		r.Thinking = ir.Thinking{Mode: ir.ThinkOff}
		r.OutputFormat = json.RawMessage(`{"type":"json_schema","name":"out","strict":true,"schema":{"type":"object","properties":{"a":{"type":"string"}}}}`)
		return r
	case "multi_turn":
		r := base()
		r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys fixed")}}
		r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}
		r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer"}}}`)}}
		r.Messages = []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("q1")}}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				thinking("", "rs1.noid"),
				{Kind: ir.KindText, Text: ir.S("a1")},
				{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "call_1", Name: "f", Input: json.RawMessage(`{"x":1}`)}},
			}},
			{Role: ir.RoleUser, Blocks: []ir.Block{
				{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "call_1", Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("r1")}}}},
			}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				thinking("rs_mid", "rs1.id"),
				{Kind: ir.KindText, Text: ir.S("a2")},
				{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "call_2", Name: "f", Input: json.RawMessage(`{"x":2}`)}},
			}},
			{Role: ir.RoleUser, Blocks: []ir.Block{
				{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "call_2", Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("r2")}}}},
			}},
		}
		return r
	}
	return nil
}
