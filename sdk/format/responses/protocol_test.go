package responses

import (
	"encoding/json"
	"strings"
	"testing"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

func fptr(v float64) *float64 { return &v }
func bptr(v bool) *bool       { return &v }

func baseReq() *ir.Request {
	return &ir.Request{
		Model:    "m",
		Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{rtext("hi")}}},
	}
}

func TestGenericParamsAndInstructions(t *testing.T) {
	r := baseReq()
	r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys")}}
	r.MaxTokens = 123
	r.Sampling = ir.Sampling{Temperature: fptr(0), TopP: fptr(0.9), Stop: []string{"x"}}
	obj, drops := encodeResponses(t, r)
	if obj["max_output_tokens"] != float64(123) || obj["temperature"] != float64(0) || obj["top_p"] != 0.9 {
		t.Fatalf("采样参数：%#v", obj)
	}
	if _, ok := obj["stop"]; ok || !hasDrop(drops, "sampling.stop", "stop") {
		t.Errorf("stop 应丢弃并记录：%#v %+v", obj, drops)
	}
	if obj["instructions"] != "sys" || obj["store"] != false || obj["stream"] != true {
		t.Errorf("基础字段：%#v", obj)
	}
	for _, k := range []string{"reasoning", "include", "parallel_tool_calls", "tool_choice", "tools"} {
		if _, ok := obj[k]; ok {
			t.Errorf("没给 %s 不该写：%#v", k, obj)
		}
	}

	r = baseReq()
	r.MaxTokens = -1
	obj, drops = encodeResponses(t, r)
	if _, ok := obj["max_output_tokens"]; ok || !hasDrop(drops, "max_tokens", "max_tokens") {
		t.Errorf("负 max_tokens：%#v %+v", obj, drops)
	}

	r = baseReq()
	r.System = []ir.Block{{Kind: ir.KindImage}}
	obj, drops = encodeResponses(t, r)
	if _, ok := obj["instructions"]; ok {
		t.Errorf("没有文字系统提示不该写 instructions：%#v", obj)
	}
	if !hasDrop(drops, "system[0]", "system.image") {
		t.Errorf("非文字系统块要记丢弃：%+v", drops)
	}
}

func TestGenericReasoningMapping(t *testing.T) {
	cases := []struct {
		name       string
		thinking   ir.Thinking
		effort     string
		hasReas    bool
		wantDrop   string
		wantAction string
		wantReason bool
	}{
		{"没写", ir.Thinking{}, "", false, "", "", false},
		{"off", ir.Thinking{Mode: ir.ThinkOff}, "", false, "thinking.mode", "delete", false},
		{"off覆盖effort", ir.Thinking{Mode: ir.ThinkOff, Effort: "high"}, "", false, "thinking.mode", "delete", false},
		{"budget-1", ir.Thinking{Mode: ir.ThinkBudget, Budget: -1}, "", false, "thinking.budget", "delete", false},
		{"budget0", ir.Thinking{Mode: ir.ThinkBudget, Budget: 0}, "", false, "thinking.budget", "delete", false},
		{"budget负", ir.Thinking{Mode: ir.ThinkBudget, Budget: -5}, "", false, "thinking.budget", "delete", false},
		{"budget低", ir.Thinking{Mode: ir.ThinkBudget, Budget: 1000}, "low", true, "thinking.budget", "rewrite", true},
		{"budget中", ir.Thinking{Mode: ir.ThinkBudget, Budget: 2048}, "medium", true, "thinking.budget", "rewrite", true},
		{"budget中2", ir.Thinking{Mode: ir.ThinkBudget, Budget: 16383}, "medium", true, "thinking.budget", "rewrite", true},
		{"budget高", ir.Thinking{Mode: ir.ThinkBudget, Budget: 16384}, "high", true, "thinking.budget", "rewrite", true},
		{"adaptive空", ir.Thinking{Mode: ir.ThinkAdaptive}, "high", true, "thinking.effort", "rewrite", true},
		{"adaptive-minimal", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "minimal"}, "minimal", true, "", "", true},
		{"adaptive-low", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "low"}, "low", true, "", "", true},
		{"adaptive-medium", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "medium"}, "medium", true, "", "", true},
		{"adaptive-high", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}, "high", true, "", "", true},
		{"adaptive-xhigh", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "xhigh"}, "xhigh", true, "", "", true},
		{"adaptive-max", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "max"}, "high", true, "thinking.effort", "rewrite", true},
		{"adaptive-未知", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "ultra"}, "high", true, "thinking.effort", "rewrite", true},
		{"只有effort", ir.Thinking{Effort: "medium"}, "medium", true, "", "", true},
		{"未知模式", ir.Thinking{Mode: "weird"}, "", false, "thinking.mode", "delete", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := baseReq()
			r.Thinking = c.thinking
			obj, drops := encodeResponses(t, r)
			rs, has := obj["reasoning"]
			if has != c.hasReas {
				t.Fatalf("reasoning 有无：%v，要 %v：%#v", has, c.hasReas, obj)
			}
			if has {
				m := asMap(t, rs)
				if m["effort"] != c.effort {
					t.Fatalf("effort=%v，要 %s", m["effort"], c.effort)
				}
				inc, ok := obj["include"].([]any)
				if !ok || len(inc) != 1 || inc[0] != "reasoning.encrypted_content" {
					t.Errorf("写了 reasoning 要 include 加密内容：%#v", obj["include"])
				}
			} else {
				if _, ok := obj["include"]; ok {
					t.Errorf("没写 reasoning 不该写 include：%#v", obj)
				}
			}
			if c.wantDrop != "" {
				found := false
				for _, d := range drops {
					if d.Path == c.wantDrop && d.What == c.wantDrop {
						found = true
						if d.Action != c.wantAction || d.Reason == "" {
							t.Errorf("丢弃 %s 动作/原因不对：%+v", c.wantDrop, d)
						}
					}
				}
				if !found {
					t.Errorf("要记丢弃 %s：%+v", c.wantDrop, drops)
				}
			} else if len(drops) != 0 {
				t.Errorf("标准档位不该记丢弃：%+v", drops)
			}
		})
	}
}

func TestGenericIncludeMergeAndSummary(t *testing.T) {
	r := baseReq()
	r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"include":           json.RawMessage(`["web_search_call.action.sources"]`),
		"reasoning.summary": json.RawMessage(`"auto"`),
	}}}
	obj, drops := encodeResponses(t, r)
	inc := asList(t, obj["include"])
	if len(inc) != 2 || inc[0] != "web_search_call.action.sources" || inc[1] != "reasoning.encrypted_content" {
		t.Errorf("include 合并且保留原值：%#v", inc)
	}
	if asMap(t, obj["reasoning"])["summary"] != "auto" {
		t.Errorf("reasoning.summary 保留：%#v", obj["reasoning"])
	}
	for _, d := range drops {
		if d.What == "include" || strings.Contains(d.Path, "include") {
			t.Errorf("合并不该记丢弃：%+v", d)
		}
	}

	// 已有 encrypted_content 不重复。
	r = baseReq()
	r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"include": json.RawMessage(`["reasoning.encrypted_content","x"]`),
	}}}
	obj, _ = encodeResponses(t, r)
	inc = asList(t, obj["include"])
	if len(inc) != 2 || inc[0] != "reasoning.encrypted_content" || inc[1] != "x" {
		t.Errorf("不重复 append：%#v", inc)
	}

	// 没写 reasoning：保留原生 include；残留的 reasoning.effort 不写回，summary 保留。
	r = baseReq()
	r.Thinking = ir.Thinking{Mode: ir.ThinkOff}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"include":           json.RawMessage(`["web_search_call.action.sources"]`),
		"reasoning.effort":  json.RawMessage(`"high"`),
		"reasoning.summary": json.RawMessage(`"auto"`),
	}}}
	obj, _ = encodeResponses(t, r)
	if inc = asList(t, obj["include"]); len(inc) != 1 || inc[0] != "web_search_call.action.sources" {
		t.Errorf("没写 reasoning 保留原 include：%#v", inc)
	}
	rs := asMap(t, obj["reasoning"])
	if _, ok := rs["effort"]; ok || rs["summary"] != "auto" {
		t.Errorf("残留 effort 要删、summary 保留：%#v", rs)
	}
}

func TestGenericToolsStrictSchemaAndParallel(t *testing.T) {
	schemaRaw := `{"$schema":"http://x","type":"object","properties":{"tags":{"type":"array","uniqueItems":true,"items":{"type":"string"}},"n":{"type":"number","minimum":1e30}},"$defs":{"a":{"type":"string"}}}`
	r := baseReq()
	r.Tools = []ir.Tool{{
		Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(schemaRaw),
		Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"strict": json.RawMessage(`true`)}}},
	}}
	obj, drops := encodeResponses(t, r)
	tools := asList(t, obj["tools"])
	if len(tools) != 1 {
		t.Fatalf("工具数：%#v", tools)
	}
	tool := asMap(t, tools[0])
	if tool["strict"] != true {
		t.Errorf("Claude 显式 strict true 保留：%#v", tool)
	}
	if _, ok := obj["tool_choice"]; ok || obj["parallel_tool_calls"] != nil {
		t.Errorf("没给 tool_choice/parallel 不写：%#v", obj)
	}
	for _, d := range drops {
		if strings.Contains(d.Path, "strict") {
			t.Errorf("已消费的 strict 不该记丢弃：%+v", d)
		}
	}
	gotSchema, _ := json.Marshal(tool["parameters"])
	for _, key := range []string{"$schema", "uniqueItems", "minimum", "$defs"} {
		if !strings.Contains(string(gotSchema), key) {
			t.Errorf("通用 Responses 不删合法约束 %s：%s", key, gotSchema)
		}
	}

	// Claude 普通工具（无 strict）写 false；缺 properties 补空。
	r = baseReq()
	r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{"type":"object"}`)}}
	r.ToolChoice = ir.ToolChoice{Mode: "auto"}
	r.ParallelTools = bptr(false)
	obj, _ = encodeResponses(t, r)
	tool = asMap(t, asList(t, obj["tools"])[0])
	if tool["strict"] != false {
		t.Errorf("没显式 strict 写 false：%#v", tool)
	}
	if p := asMap(t, tool["parameters"]); p["type"] != "object" || asMap(t, p["properties"]) == nil {
		t.Errorf("补 type/properties：%#v", p)
	}
	if obj["tool_choice"] != "auto" || obj["parallel_tool_calls"] != false {
		t.Errorf("显式 tool_choice/parallel false 写出：%#v", obj)
	}

	// 空 schema 补 type object。
	r = baseReq()
	r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{}`)}}
	obj, _ = encodeResponses(t, r)
	tool = asMap(t, asList(t, obj["tools"])[0])
	if p := asMap(t, tool["parameters"]); p["type"] != "object" || asMap(t, p["properties"]) == nil {
		t.Errorf("空 schema：%#v", p)
	}

	// Chat 显式 false 也写出，不记丢弃。
	r = baseReq()
	r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{"type":"object","properties":{}}`),
		Ext: ir.Ext{llm.FormatChat: {Known: map[string]json.RawMessage{"strict": json.RawMessage(`false`)}}}}}
	obj, drops = encodeResponses(t, r)
	if asMap(t, asList(t, obj["tools"])[0])["strict"] != false {
		t.Errorf("Chat strict false：%#v", obj)
	}
	for _, d := range drops {
		if strings.Contains(d.Path, "strict") {
			t.Errorf("Chat strict 不该记丢弃：%+v", d)
		}
	}
}

func TestGenericWebSearchNativeAndRejected(t *testing.T) {
	r := baseReq()
	r.Tools = []ir.Tool{{Kind: ir.ToolWebSearch, Name: "web_search", Ext: ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"type":                json.RawMessage(`"web_search_preview"`),
		"search_context_size": json.RawMessage(`"medium"`),
		"user_location":       json.RawMessage(`{"type":"approximate","country":"CN"}`),
	}}}}}
	r.ToolChoice = ir.ToolChoice{}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"tool_choice": json.RawMessage(`{"type":"web_search_preview"}`),
		"include":     json.RawMessage(`["web_search_call.action.sources"]`),
	}}}
	obj, drops := encodeResponses(t, r)
	tools := asList(t, obj["tools"])
	if len(tools) != 1 {
		t.Fatalf("原生 web_search 要写回：%#v", tools)
	}
	tw := asMap(t, tools[0])
	if tw["type"] != "web_search_preview" || tw["search_context_size"] != "medium" {
		t.Errorf("原生工具定义保留：%#v", tw)
	}
	tc, ok := obj["tool_choice"].(map[string]any)
	if !ok || tc["type"] != "web_search_preview" {
		t.Errorf("原生 tool_choice 保留：%#v", obj["tool_choice"])
	}
	if inc := asList(t, obj["include"]); len(inc) != 1 || inc[0] != "web_search_call.action.sources" {
		t.Errorf("search include 保留：%#v", obj["include"])
	}
	for _, d := range drops {
		if strings.HasPrefix(d.What, "web_search") || d.What == "tool.web_search" {
			t.Errorf("原生 web_search 不该记错误丢弃：%+v", d)
		}
	}
	r = baseReq()
	r.Tools = []ir.Tool{{Kind: ir.ToolWebSearch, Name: "web_search", Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"type": json.RawMessage(`"web_search_20250305"`)}}}}}
	if _, _, err := (Codec{}).EncodeRequest(r, EncodeOptions{}); err != ErrWebSearch {
		t.Errorf("非原生 web_search 要报 ErrWebSearch：%v", err)
	}
}

func TestGenericReasoningIDNotWritten(t *testing.T) {
	think := func(known map[string]json.RawMessage, model string) ir.Block {
		return ir.Block{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{
			llm.FormatResponses: {Model: model, Known: known},
		}}
	}
	other := json.RawMessage(`"` + string(ir.AcctTag("other")) + `"`)
	r := baseReq()
	r.Account = "acct1"
	r.Messages = append(r.Messages, ir.Message{Role: ir.RoleAssistant, Blocks: []ir.Block{
		think(map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"rs1.abc"`), "id": json.RawMessage(`"rs_1"`), "acct": json.RawMessage(`"` + string(ir.AcctTag("acct1")) + `"`)}, "m"),
		think(map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"rs1.noid"`)}, "m"),
		think(map[string]json.RawMessage{"id": json.RawMessage(`"rs_only"`)}, "m"),
		think(map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"rs1.old"`), "id": json.RawMessage(`"rs_old"`)}, "old"),
		think(map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"rs1.acct"`), "id": json.RawMessage(`"rs_acct"`), "acct": other}, "m"),
		rtext("答"),
	}})
	obj, drops := encodeResponses(t, r)
	var got []map[string]any
	for _, it := range inputItems(t, obj) {
		if it["type"] == "reasoning" {
			got = append(got, it)
		}
	}
	if len(got) != 2 {
		t.Fatalf("只留同模型同账号带密文的两条：%#v", got)
	}
	for _, it := range got {
		if _, ok := it["id"]; ok {
			t.Errorf("通用 Responses 不写推理 id：%#v", it)
		}
		if _, ok := it["acct"]; ok {
			t.Errorf("内部 acct 不能进请求：%#v", it)
		}
	}
	if len(drops) != 3 {
		t.Errorf("无密文/换模型/换账号各记一条：%+v", drops)
	}
}

func TestGenericDecodeEncodeRoundtrip(t *testing.T) {
	body := `{"model":"m","instructions":"sys","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],` +
		`"tools":[{"type":"function","name":"f","strict":true,"parameters":{"type":"object","properties":{"x":{"type":"string"}},"$defs":{"a":{"type":"string"}}}}],` +
		`"tool_choice":"auto","parallel_tool_calls":false,"reasoning":{"summary":"auto"},"store":false,"stream":false,` +
		`"include":["web_search_call.action.sources"],"previous_response_id":null,"max_output_tokens":77,"temperature":0,"top_p":0.5}`
	r, err := (Codec{}).DecodeRequest(jsonv.ParseBody([]byte(body)), nil)
	if err != nil {
		t.Fatal(err)
	}
	obj, drops := encodeResponses(t, r)
	if obj["instructions"] != "sys" || obj["max_output_tokens"] != float64(77) || obj["temperature"] != float64(0) || obj["top_p"] != 0.5 {
		t.Errorf("顶层字段：%#v", obj)
	}
	rs := asMap(t, obj["reasoning"])
	if rs["summary"] != "auto" || rs["effort"] != nil {
		t.Errorf("summary 保留且不补 effort：%#v", rs)
	}
	if inc := asList(t, obj["include"]); len(inc) != 1 || inc[0] != "web_search_call.action.sources" {
		t.Errorf("原生 include 保留：%#v", obj["include"])
	}
	tool := asMap(t, asList(t, obj["tools"])[0])
	if tool["strict"] != true {
		t.Errorf("strict true 保留：%#v", tool)
	}
	if tool["parameters"] == nil || !strings.Contains(string(mustJSON(t, tool["parameters"])), "$defs") {
		t.Errorf("schema 保留：%#v", tool)
	}
	if obj["tool_choice"] != "auto" || obj["parallel_tool_calls"] != false {
		t.Errorf("tool_choice/parallel：%#v", obj)
	}
	for _, d := range drops {
		if strings.Contains(d.Path, "include") || strings.Contains(d.Path, "strict") || strings.Contains(d.Path, "temperature") || strings.Contains(d.Path, "previous_response_id") {
			t.Errorf("不该丢：%+v", d)
		}
	}
}

func TestGenericPreviousResponseIDDroppedFromIR(t *testing.T) {
	r := baseReq()
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"previous_response_id": json.RawMessage(`"resp_1"`)}}}
	obj, drops := encodeResponses(t, r)
	if _, ok := obj["previous_response_id"]; ok || !hasDrop(drops, "previous_response_id", "previous_response_id") {
		t.Errorf("IR 里的 previous_response_id 要防御性丢弃并记录：%#v %+v", obj, drops)
	}
	if obj["store"] != false {
		t.Errorf("store 仍写 false：%#v", obj)
	}
}

func TestGenericBuildExtRestoreAndOverride(t *testing.T) {
	encodeRaw := func(r *ir.Request) (string, ir.Dropped) {
		t.Helper()
		body, drops, err := (Codec{}).encodeRequest(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(body), drops
	}
	// IR 缺省、Ext 有值：未被禁止的扩展恢复。
	r := baseReq()
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"instructions":      json.RawMessage(`"ext-sys"`),
		"temperature":       json.RawMessage(`0.7`),
		"max_output_tokens": json.RawMessage(`99`),
	}}}
	obj, _ := encodeResponses(t, r)
	if obj["instructions"] != "ext-sys" || obj["temperature"] != 0.7 || obj["max_output_tokens"] != float64(99) {
		t.Errorf("缺省字段可由 Ext 恢复：%#v", obj)
	}
	// IR 明确给值：Ext 同名旧值不覆盖、不重复。
	r = baseReq()
	r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys")}}
	r.MaxTokens = 77
	r.Sampling.Temperature = fptr(0)
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"instructions":      json.RawMessage(`"old-sys"`),
		"temperature":       json.RawMessage(`0.9`),
		"max_output_tokens": json.RawMessage(`99`),
	}}}
	raw, _ := encodeRaw(r)
	obj, _ = encodeResponses(t, r)
	if obj["instructions"] != "sys" || obj["temperature"] != float64(0) || obj["max_output_tokens"] != float64(77) {
		t.Errorf("IR 优先：%#v", obj)
	}
	for _, k := range []string{`"instructions":`, `"temperature":`, `"max_output_tokens":`} {
		if strings.Count(raw, k) != 1 {
			t.Errorf("%s 不能重复：%s", k, raw)
		}
	}
}

func TestGenericReasoningEffortFilteredFromKnownAndUnknown(t *testing.T) {
	r := baseReq()
	r.Thinking = ir.Thinking{Mode: ir.ThinkOff}
	r.Ext = ir.Ext{llm.FormatResponses: {
		Known: map[string]json.RawMessage{
			"reasoning": json.RawMessage(`{"effort":"high","summary":"auto"}`),
		},
		Unknown: map[string]json.RawMessage{
			"reasoning.effort": json.RawMessage(`"high"`),
		},
	}}
	obj, _ := encodeResponses(t, r)
	if rs, ok := obj["reasoning"].(map[string]any); !ok || rs["effort"] != nil || rs["summary"] != "auto" {
		t.Errorf("关闭思考不能恢复 effort，summary 保留：%#v", obj["reasoning"])
	}
	// 整个 reasoning 对象带 summary 时保留 summary，删 effort。
	r = baseReq()
	r.Thinking = ir.Thinking{Mode: ir.ThinkOff}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"reasoning": json.RawMessage(`{"effort":"high","summary":"auto"}`),
	}}}
	obj, _ = encodeResponses(t, r)
	rs := asMap(t, obj["reasoning"])
	if _, ok := rs["effort"]; ok || rs["summary"] != "auto" {
		t.Errorf("整个 reasoning 对象里删 effort 留 summary：%#v", rs)
	}
}

func TestGenericNativeStopDropped(t *testing.T) {
	for _, c := range []struct {
		raw  string
		drop bool
	}{
		{`"END"`, true}, {`["END","X"]`, true}, {`null`, false}, {`[]`, false}, {`[ ]`, false}, {`{ }`, false}, {`""`, false},
	} {
		r := baseReq()
		r.Ext = ir.Ext{llm.FormatResponses: {Unknown: map[string]json.RawMessage{"stop": json.RawMessage(c.raw)}}}
		obj, drops := encodeResponses(t, r)
		if _, ok := obj["stop"]; ok {
			t.Errorf("stop 不能写：%s %#v", c.raw, obj)
		}
		got := hasDrop(drops, "sampling.stop", "stop")
		if got != c.drop {
			t.Errorf("stop %s 丢弃记录=%v，要 %v：%+v", c.raw, got, c.drop, drops)
		}
	}
}

func TestGenericIncludeDedup(t *testing.T) {
	r := baseReq()
	r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"include": json.RawMessage(`["x","reasoning.encrypted_content","x","reasoning.encrypted_content"]`),
	}}}
	obj, _ := encodeResponses(t, r)
	inc := asList(t, obj["include"])
	if len(inc) != 2 || inc[0] != "x" || inc[1] != "reasoning.encrypted_content" {
		t.Errorf("合并时按原顺序去重：%#v", inc)
	}
}

func TestGenericWebSearchTypeValidation(t *testing.T) {
	for _, c := range []struct {
		name string
		ext  map[string]json.RawMessage
		ok   bool
	}{
		{"web_search", map[string]json.RawMessage{"type": json.RawMessage(`"web_search"`)}, true},
		{"preview", map[string]json.RawMessage{"type": json.RawMessage(`"web_search_preview"`)}, true},
		{"无type", map[string]json.RawMessage{"search_context_size": json.RawMessage(`"medium"`)}, false},
		{"错type", map[string]json.RawMessage{"type": json.RawMessage(`"function"`)}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := baseReq()
			r.Tools = []ir.Tool{{Kind: ir.ToolWebSearch, Name: "web_search", Ext: ir.Ext{llm.FormatResponses: {Known: c.ext}}}}
			_, _, err := (Codec{}).EncodeRequest(r, EncodeOptions{})
			if (err == nil) != c.ok {
				t.Fatalf("err=%v，要 ok=%v", err, c.ok)
			}
		})
	}
}

func TestGenericWebSearchRoundtrip(t *testing.T) {
	body := `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],` +
		`"tools":[{"type":"web_search","search_context_size":"low"}],` +
		`"tool_choice":{"type":"web_search"},"include":["web_search_call.action.sources"]}`
	r, err := (Codec{}).DecodeRequest(jsonv.ParseBody([]byte(body)), nil)
	if err != nil {
		t.Fatal(err)
	}
	obj, drops := encodeResponses(t, r)
	tools := asList(t, obj["tools"])
	if len(tools) != 1 || asMap(t, tools[0])["type"] != "web_search" || asMap(t, tools[0])["search_context_size"] != "low" {
		t.Errorf("web_search 回环：%#v", obj["tools"])
	}
	tc, _ := obj["tool_choice"].(map[string]any)
	if tc["type"] != "web_search" {
		t.Errorf("tool_choice 回环：%#v", obj["tool_choice"])
	}
	if inc := asList(t, obj["include"]); len(inc) != 1 || inc[0] != "web_search_call.action.sources" {
		t.Errorf("include 回环：%#v", obj["include"])
	}
	for _, d := range drops {
		if strings.Contains(d.What, "web_search") || strings.Contains(d.Path, "web_search") {
			t.Errorf("不该丢：%+v", d)
		}
	}
}

func TestGenericReasoningObjectMergedWithExplicitEffort(t *testing.T) {
	r := baseReq()
	r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "high"}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{
		"reasoning": json.RawMessage(`{"effort":"low","summary":"auto"}`),
	}}}
	obj, _ := encodeResponses(t, r)
	rs := asMap(t, obj["reasoning"])
	if rs["effort"] != "high" || rs["summary"] != "auto" {
		t.Errorf("IR effort 优先，summary 保留：%#v", rs)
	}
}

func TestGenericToolChoiceNoDuplicateBytes(t *testing.T) {
	rawEncode := func(r *ir.Request) (string, ir.Dropped) {
		t.Helper()
		body, drops, err := (Codec{}).encodeRequest(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(body), drops
	}
	// 原生 web_search 指定 tool_choice：原始字节里只出现一次。
	body := `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],` +
		`"tools":[{"type":"web_search"}],"tool_choice":{"type":"web_search"}}`
	r, err := (Codec{}).DecodeRequest(jsonv.ParseBody([]byte(body)), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := rawEncode(r)
	if strings.Count(raw, `"tool_choice":`) != 1 {
		t.Errorf("原生 tool_choice 只能写一次：%s", raw)
	}
	// IR 指定可见工具且 Ext 有旧值：只写 IR 值一次。
	r = baseReq()
	r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(`{"type":"object","properties":{}}`)}}
	r.ToolChoice = ir.ToolChoice{Mode: "tool", Name: "f"}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"tool_choice": json.RawMessage(`"auto"`)}}}
	raw, drops := rawEncode(r)
	if strings.Count(raw, `"tool_choice":`) != 1 || !strings.Contains(raw, `"tool_choice":{"name":"f","type":"function"}`) {
		t.Errorf("IR tool_choice 一次且优先：%s %+v", raw, drops)
	}
	// IR 指定不可见工具且 Ext 有旧值：完全不写，记一次丢弃。
	r = baseReq()
	r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "other", Schema: json.RawMessage(`{"type":"object","properties":{}}`)}}
	r.ToolChoice = ir.ToolChoice{Mode: "tool", Name: "missing"}
	r.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"tool_choice": json.RawMessage(`"auto"`)}}}
	raw, drops = rawEncode(r)
	if strings.Contains(raw, `"tool_choice"`) {
		t.Errorf("不可见工具不能写也不能由 Ext 恢复：%s", raw)
	}
	n := 0
	for _, d := range drops {
		if d.What == "tool_choice" {
			n++
		}
	}
	if n != 1 {
		t.Errorf("tool_choice 丢弃只记一次：%+v", drops)
	}
}

func TestGenericNativeStrictStates(t *testing.T) {
	for _, c := range []struct {
		name string
		tool string
		want bool
	}{
		{"缺省写false", `{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}`, false},
		{"显式false", `{"type":"function","name":"f","strict":false,"parameters":{"type":"object","properties":{}}}`, false},
		{"显式true", `{"type":"function","name":"f","strict":true,"parameters":{"type":"object","properties":{}}}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			body := `{"model":"m","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}],"tools":[` + c.tool + `]}`
			r, err := (Codec{}).DecodeRequest(jsonv.ParseBody([]byte(body)), nil)
			if err != nil {
				t.Fatal(err)
			}
			obj, _ := encodeResponses(t, r)
			tool := asMap(t, asList(t, obj["tools"])[0])
			if tool["strict"] != c.want {
				t.Fatalf("strict=%v，要 %v", tool["strict"], c.want)
			}
		})
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGenericMultiTurnReasoningToolOrder(t *testing.T) {
	r := &ir.Request{
		Model: "m",
		Messages: []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{rtext("q")}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{
				{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{
					llm.FormatResponses: {Model: "m", Known: map[string]json.RawMessage{
						"encrypted_content": json.RawMessage(`"rs1.enc"`),
						"id":                json.RawMessage(`"rs_1"`),
					}},
				}},
				rcall("c1", "f"),
			}},
			{Role: ir.RoleUser, Blocks: []ir.Block{rresult("c1", rtext("ok"))}},
		},
	}
	obj, _ := encodeResponses(t, r)
	items := inputItems(t, obj)
	var types []string
	for _, it := range items {
		typ, _ := it["type"].(string)
		types = append(types, typ)
		if typ == "reasoning" {
			if _, ok := it["id"]; ok {
				t.Errorf("通用 Responses 不写推理 id：%#v", it)
			}
			if it["encrypted_content"] != "rs1.enc" {
				t.Errorf("密文保留：%#v", it)
			}
		}
	}
	want := []string{"message", "reasoning", "function_call", "function_call_output"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Fatalf("历史顺序 %v，要 %v", types, want)
	}
}
