package codex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

func codexBReq() *ir.Request {
	return &ir.Request{
		Model:    "m",
		Account:  "acct1",
		Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("hi")}}}},
	}
}

func codexBounds() (ids *ids, o *Options) {
	now := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	d := Defaults()
	return newIDs("seed", "node", now, now), &d
}

func TestCodexEffortProfile(t *testing.T) {
	cases := []struct {
		name string
		in   ir.Thinking
		want string
		ok   bool
		drop string
	}{
		{"没写默认medium", ir.Thinking{}, "medium", true, ""},
		{"off-none", ir.Thinking{Mode: ir.ThinkOff}, "none", true, ""},
		{"预算-1不写", ir.Thinking{Mode: ir.ThinkBudget, Budget: -1}, "", false, "thinking.budget"},
		{"预算0-none", ir.Thinking{Mode: ir.ThinkBudget, Budget: 0}, "none", true, ""},
		{"预算低", ir.Thinking{Mode: ir.ThinkBudget, Budget: 1000}, "low", true, "thinking.budget"},
		{"预算中", ir.Thinking{Mode: ir.ThinkBudget, Budget: 5000}, "medium", true, "thinking.budget"},
		{"预算高", ir.Thinking{Mode: ir.ThinkBudget, Budget: 16384}, "high", true, "thinking.budget"},
		{"adaptive空-high", ir.Thinking{Mode: ir.ThinkAdaptive}, "high", true, ""},
		{"adaptive-xhigh", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "xhigh"}, "xhigh", true, ""},
		{"adaptive-max-xhigh", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "max"}, "xhigh", true, "thinking.effort"},
		{"adaptive未知-medium", ir.Thinking{Mode: ir.ThinkAdaptive, Effort: "ultra"}, "medium", true, "thinking.effort"},
		{"未知模式-medium", ir.Thinking{Mode: "weird"}, "medium", true, "thinking.mode"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := codexBReq()
			r.Thinking = c.in
			e := &encoder{Encoder: &responses.Encoder{Req: r}}
			got, ok := e.codexEffort()
			if got != c.want || ok != c.ok {
				t.Fatalf("codexEffort=%q,%v，要 %q,%v", got, ok, c.want, c.ok)
			}
			if c.drop != "" && !codexHasDrop(e.Drops, c.drop, c.drop) {
				t.Errorf("要记丢弃 %s：%+v", c.drop, e.Drops)
			}
		})
	}
}

func codexHasDrop(ds ir.Dropped, path, what string) bool {
	for _, d := range ds {
		if d.Path == path && d.What == what {
			return true
		}
	}
	return false
}

func TestCodexDropUnsent(t *testing.T) {
	r := codexBReq()
	r.MaxTokens = 100
	temp, top := 0.5, 0.9
	r.Sampling = ir.Sampling{Temperature: &temp, TopP: &top, Stop: []string{"x"}}
	e := &encoder{Encoder: &responses.Encoder{Req: r}}
	e.dropUnsent()
	for _, p := range []string{"max_tokens", "sampling.temperature", "sampling.top_p", "sampling.stop"} {
		if !codexHasDrop(e.Drops, p, map[string]string{"max_tokens": "max_tokens", "sampling.temperature": "temperature", "sampling.top_p": "top_p", "sampling.stop": "stop"}[p]) {
			t.Errorf("缺丢弃 %s：%+v", p, e.Drops)
		}
	}
	for _, d := range e.Drops {
		if !d.Routine || !strings.Contains(d.Reason, "Codex 订阅后端不收") {
			t.Errorf("丢弃原因要保持：%+v", d)
		}
	}
}

func codexFindTool(body []byte, name string) map[string]any {
	var obj any
	if json.Unmarshal(body, &obj) != nil {
		return nil
	}
	var walk func(v any) map[string]any
	walk = func(v any) map[string]any {
		switch x := v.(type) {
		case map[string]any:
			if x["type"] == "function" && x["name"] == name {
				return x
			}
			for _, c := range x {
				if r := walk(c); r != nil {
					return r
				}
			}
		case []any:
			for _, c := range x {
				if r := walk(c); r != nil {
					return r
				}
			}
		}
		return nil
	}
	return walk(obj)
}

func TestCodexOfficialRequestShapeHTTPKeepsProfile(t *testing.T) {
	r := codexBReq()
	r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys")}}
	r.MaxTokens = 100
	temp := 0.2
	r.Sampling = ir.Sampling{Temperature: &temp, Stop: []string{"x"}}
	r.Tools = []ir.Tool{{Kind: ir.ToolFunction, Name: "f", Schema: json.RawMessage(
		`{"$schema":"http://x","type":"object","properties":{"tags":{"type":"array","uniqueItems":true,"items":{"type":"string"}},"s":{"type":"string","pattern":"^\\p{L}+$"}}}`)}}
	x, o := codexBounds()
	body, drops, err := officialRequest(o, r, x, false, shapeHTTP, "", "codex_exec", "")
	if err != nil {
		t.Fatal(err)
	}
	s := string(body.body)
	for _, want := range []string{`"parallel_tool_calls":false`, `"store":false`, `"include":["reasoning.encrypted_content"]`, `"effort":"medium"`} {
		if !strings.Contains(s, want) {
			t.Errorf("HTTP 请求体缺 %s：%s", want, s)
		}
	}
	for _, bad := range []string{`"max_output_tokens"`, `"temperature"`, `"stop"`, `"strict":true`} {
		if strings.Contains(s, bad) {
			t.Errorf("HTTP 请求体不该有 %s：%s", bad, s)
		}
	}
	tool := codexFindTool(body.body, "f")
	if tool == nil {
		t.Fatalf("找不到工具 f：%s", s)
	}
	if tool["strict"] != false {
		t.Errorf("Codex 工具 strict 固定 false：%#v", tool)
	}
	params, _ := json.Marshal(tool["parameters"])
	ps := string(params)
	for _, bad := range []string{`$schema`, `uniqueItems`, `pattern`} {
		if strings.Contains(ps, bad) {
			t.Errorf("Codex schema 清理没删 %s：%s", bad, ps)
		}
	}
	for _, p := range []string{"max_tokens", "sampling.temperature", "sampling.stop"} {
		if !codexHasDrop(drops, p, map[string]string{"max_tokens": "max_tokens", "sampling.temperature": "temperature", "sampling.stop": "stop"}[p]) {
			t.Errorf("缺采样参数丢弃 %s：%+v", p, drops)
		}
	}
}

func TestCodexOfficialRequestReasoningID(t *testing.T) {
	think := func(id, enc, model, acct string) ir.Block {
		known := map[string]json.RawMessage{"encrypted_content": json.RawMessage(`"` + enc + `"`)}
		if id != "" {
			known["id"] = json.RawMessage(`"` + id + `"`)
		}
		if acct != "" {
			known["acct"] = json.RawMessage(`"` + acct + `"`)
		}
		return ir.Block{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{
			llm.FormatResponses: {Model: model, Known: known},
		}}
	}
	reasoningItems := func(body []byte) []map[string]any {
		var obj map[string]any
		if json.Unmarshal(body, &obj) != nil {
			t.Fatalf("坏 JSON：%s", body)
		}
		var out []map[string]any
		items, _ := obj["input"].([]any)
		for _, it := range items {
			m, _ := it.(map[string]any)
			if m["type"] == "reasoning" {
				out = append(out, m)
			}
		}
		return out
	}
	// 有 id 沿用。
	r := codexBReq()
	r.Messages = append(r.Messages,
		ir.Message{Role: ir.RoleAssistant, Blocks: []ir.Block{think("rs_given", "rs1.a", "m", "")}},
		ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}})
	x, o := codexBounds()
	body, _, err := officialRequest(o, r, x, false, shapeHTTP, "", "codex_exec", "")
	if err != nil {
		t.Fatal(err)
	}
	items := reasoningItems(body.body)
	if len(items) != 1 || items[0]["id"] != "rs_given" || items[0]["encrypted_content"] != "rs1.a" {
		t.Errorf("有 id 要沿用：%#v", items)
	}
	// 没 id 生成 rs_ 形状。
	r = codexBReq()
	r.Messages = append(r.Messages,
		ir.Message{Role: ir.RoleAssistant, Blocks: []ir.Block{think("", "rs1.b", "m", "")}},
		ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}})
	x, o = codexBounds()
	body, _, err = officialRequest(o, r, x, false, shapeHTTP, "", "codex_exec", "")
	if err != nil {
		t.Fatal(err)
	}
	items = reasoningItems(body.body)
	if len(items) != 1 || !strings.HasPrefix(items[0]["id"].(string), "rs_") || len(items[0]["id"].(string)) < 4 {
		t.Errorf("没 id 要生成 rs_：%#v", items)
	}
	// 换模型丢弃；换账号丢弃。
	for _, c := range []struct{ model, acct string }{{"old", ""}, {"m", string(ir.AcctTag("other"))}} {
		r = codexBReq()
		r.Messages = append(r.Messages,
			ir.Message{Role: ir.RoleAssistant, Blocks: []ir.Block{think("rs_x", "rs1.c", c.model, c.acct)}},
			ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("ok")}}})
		x, o = codexBounds()
		body, drops, err := officialRequest(o, r, x, false, shapeHTTP, "", "codex_exec", "")
		if err != nil {
			t.Fatal(err)
		}
		if got := reasoningItems(body.body); len(got) != 0 {
			t.Errorf("换模型/换账号要丢：%#v", got)
		}
		if !codexHasDrop(drops, "messages[1].blocks[0]", "thinking.signature") {
			t.Errorf("要记 thinking.signature 丢弃：%+v", drops)
		}
	}
}

func TestCodexOfficialRequestShapeWSFrames(t *testing.T) {
	r := codexBReq()
	r.System = []ir.Block{{Kind: ir.KindText, Text: ir.S("sys")}}
	x, o := codexBounds()
	body, _, err := officialRequest(o, r, x, false, shapeWS, "", "codex_exec", "")
	if err != nil {
		t.Fatal(err)
	}
	formal := string(body.body)
	if !strings.Contains(formal, `"type":"response.create"`) || !strings.Contains(formal, `"previous_response_id"`) ||
		!strings.Contains(formal, `"parallel_tool_calls":false`) || !strings.Contains(formal, `"effort":"medium"`) {
		t.Errorf("WS 正式帧：%s", formal)
	}
	if len(body.prewarm) == 0 || !strings.Contains(string(body.prewarm), `"generate":false`) {
		t.Errorf("WS 预热帧：%s", body.prewarm)
	}
	if !strings.Contains(string(body.prewarm), `"parallel_tool_calls":false`) || !strings.Contains(string(body.prewarm), `"effort":"medium"`) {
		t.Errorf("预热帧参数：%s", body.prewarm)
	}
}

func asMapAny(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("不是对象：%#v", v)
	}
	return m
}

func sumHex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

type codexByteCase struct {
	name    string
	keep    bool
	http    string
	frame   string
	prewarm string
}

// TestCodexOfficialByteRegression 锁住 Codex 官方组装的 HTTP 请求体、WS 正式帧和预热帧字节不变。
// 期望哈希按 Codex 0.180.0 源码形状计算（client_metadata 用 originator、不再有 mcp_attribution；WS 正式帧 body 带 sampling_request_id、预热帧不带），
// 用 codexByteRequest 的同一份输入算出；每个场景用新请求副本。
var codexByteCases = []codexByteCase{
	{"base", false,
		"94d7d19bbc1b920a7a402f47b173c4f8f7be8b270f7b9fb86b9154b9968a9e31",
		"f5038490523dc6e135d2c565c1117a191ac94b91833ae73d416bcd7958835ce1",
		"41fdecb7f5998d73e0a68173ab66d19d6bb773b1d8b163d0e0396cb2af4f7082"},
	{"long_names", false,
		"5d8b9f432ec4ad932eb4be3e73a15ca4a4de2baf882cc0b804caa6f0c479ff15",
		"c3c79da552006066d139efec136c4aca345dbba5a6d4e514e76ff4f07482bed6",
		"1b9338fd95a489aa190274f7735ffe5bf7473e6a86a81a591be534e46a8e3842"},
	{"keep_names", true,
		"fe485683e225ed95d2acc7537b641e0ebac185e5788ac302da29bf4602d10e25",
		"10c86d6448c1fb6b5bea539ce5157c8d694a8653de1f6e6c41b7b10d72a199b6",
		"a9709ae03b2d40fe5ba5902655c3435e3750a1694813cb0668fee5b0e36db12c"},
	{"keep_names_tool_choice", true,
		"8a937789bce4e1c76e699ccb4e268b736b883cb5f33a2ae0bde991e786e62162",
		"c0c90e96e940f083d2069b9433c9528dba20e1348fbded8a0cd4a6647e3e246b",
		"1b9338fd95a489aa190274f7735ffe5bf7473e6a86a81a591be534e46a8e3842"},
	{"plain_sampling", false,
		"c9456b5cc056f60ab87fb4d34f72e567f2c5aeb532cf097f74e581a08084e8e5",
		"92e21bab263c9f5f2c8ffd0db318e3f95e9be531be6e2c526397046f4a62a7d0",
		"481248c7e288539613ffb8767976523cd5984213b63811f756bc23d81380ee59"},
	{"output_format_off", false,
		"e5272801f4d7ff5313d86d045ceb4a2ce324ade3176b5f8217bd5ed0de52742d",
		"b50097f469b2a710f0837d953b3e96b1eb557434e4d3a65b4b2e77763f59d0d4",
		"be1d1d5889c7ad951063487e8973e9e43ad7e9fc02d82dea80700deac68688f9"},
	{"multi_turn", false,
		"4783a7fe8d8754ea50c23b3ba68b116953de448a0733316ce0eab36846108f5d",
		"f9cc102f224481d99945bec4f338ab6a954ce0de46fbd14791478f9d427b71cd",
		"a9709ae03b2d40fe5ba5902655c3435e3750a1694813cb0668fee5b0e36db12c"},
}

func TestCodexOfficialByteRegression(t *testing.T) {
	now := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	for _, c := range codexByteCases {
		t.Run(c.name, func(t *testing.T) {
			d := Defaults()
			httpIDs := newIDs("seed", "node", now, now)
			httpIDs.sampling = uuidOf(4, "sampling", "req-fixed", "node")
			httpB, drops, err := officialRequest(&d, codexByteRequest(c.name), httpIDs, c.keep, shapeHTTP, "exec", "codex_exec", "")
			if err != nil {
				t.Fatal(err)
			}
			if got := sumHex(httpB.body); got != c.http {
				t.Errorf("HTTP 请求体变了：%s", got)
			}
			wsIDs := newIDs("seed", "node", now, now)
			wsIDs.sampling = uuidOf(4, "sampling", "req-fixed", "node")
			wsB, _, err := officialRequest(&d, codexByteRequest(c.name), wsIDs, c.keep, shapeWS, "exec", "codex_exec", "")
			if err != nil {
				t.Fatal(err)
			}
			if got := sumHex(wsB.frame("resp_fixed_previous")); got != c.frame {
				t.Errorf("WS 正式帧变了：%s", got)
			}
			if got := sumHex(wsB.prewarm); got != c.prewarm {
				t.Errorf("WS 预热帧变了：%s", got)
			}
			verifyCodexByteSemantics(t, c.name, httpB.body, drops)
			verifyClientMetadataOnly(t, "ws frame", wsB.frame("resp_fixed_previous"), true)
			verifyClientMetadataOnly(t, "ws prewarm", wsB.prewarm, false)
		})
	}
}

// codexWalk 遍历 JSON 里所有对象。
func codexWalk(v any, fn func(map[string]any)) {
	switch x := v.(type) {
	case map[string]any:
		fn(x)
		for _, c := range x {
			codexWalk(c, fn)
		}
	case []any:
		for _, c := range x {
			codexWalk(c, fn)
		}
	}
}

var samplingIDRe = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func verifyClientMetadataOnly(t *testing.T, label string, body []byte, wantSampling bool) {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("%s 不是 JSON：%v", label, err)
	}
	cm, ok := obj["client_metadata"].(map[string]any)
	if !ok || cm["originator"] != "codex_exec" {
		t.Errorf("%s client_metadata originator：%#v", label, obj["client_metadata"])
	}
	for _, k := range []string{"mcp_attribution", "sampling_request_id", "predecessor_response_ids", "ws_request_header_oai_client_session"} {
		if _, ok := cm[k]; ok {
			t.Errorf("%s 不该写顶层 %s", label, k)
		}
	}
	tm, _ := cm["x-codex-turn-metadata"].(string)
	hasSampling := strings.Contains(tm, `"sampling_request_id":`)
	if hasSampling != wantSampling {
		t.Errorf("%s sampling_request_id：有=%v，要 %v：%s", label, hasSampling, wantSampling, tm)
	}
	if wantSampling {
		var parsed map[string]any
		if err := json.Unmarshal([]byte(tm), &parsed); err != nil {
			t.Fatalf("%s turn metadata 不是 JSON：%v", label, err)
		}
		id, _ := parsed["sampling_request_id"].(string)
		if !samplingIDRe.MatchString(id) {
			t.Errorf("%s sampling_request_id 不是 UUIDv4：%q", label, id)
		}
	}
}

func verifyCodexByteSemantics(t *testing.T, name string, body []byte, drops ir.Dropped) {
	t.Helper()
	s := string(body)
	var obj map[string]any
	if err := json.Unmarshal(body, &obj); err != nil {
		t.Fatalf("不是 JSON：%v", err)
	}
	cm := asMapAny(t, obj["client_metadata"])
	if cm["originator"] != "codex_exec" {
		t.Errorf("client_metadata 缺 originator=codex_exec：%v", cm["originator"])
	}
	for _, k := range []string{"mcp_attribution", "ws_request_header_oai_client_session"} {
		if _, ok := cm[k]; ok {
			t.Errorf("自定义 HTTP provider 不该写顶层 %s：%v", k, cm[k])
		}
	}
	if tm, ok := cm["x-codex-turn-metadata"].(string); ok {
		if !strings.Contains(tm, "sampling_request_id") {
			t.Errorf("自定义 HTTP provider 的 turn metadata 应带 sampling_request_id：%s", tm)
		}
		if !strings.Contains(tm, "predecessor_response_ids") {
			t.Errorf("自定义 HTTP provider 的 turn metadata 应带 predecessor_response_ids：%s", tm)
		}
	}
	var calls []map[string]any
	codexWalk(obj, func(m map[string]any) {
		if m["type"] == "function_call" {
			calls = append(calls, m)
		}
	})
	switch name {
	case "long_names":
		long := strings.Repeat("t", 70)
		short := long[:64]
		if codexFindTool(body, long) != nil || codexFindTool(body, short) == nil {
			t.Errorf("keepNames=false 工具定义应缩短为 64 字符")
		}
		if tc, _ := obj["tool_choice"].(map[string]any); tc["name"] != short {
			t.Errorf("tool_choice 用缩短名：%v", obj["tool_choice"])
		}
		if len(calls) != 1 || calls[0]["name"] != short {
			t.Errorf("历史调用用缩短名：%v", calls)
		}
	case "keep_names":
		long := strings.Repeat("t", 70)
		short := long[:64]
		if codexFindTool(body, long) == nil || codexFindTool(body, short) != nil {
			t.Errorf("keepNames=true 工具定义保留原名")
		}
		if len(calls) != 1 || calls[0]["name"] != long {
			t.Errorf("历史调用保留原名：%v", calls)
		}
	case "plain_sampling":
		if strings.Contains(s, "additional_tools") || !strings.Contains(s, `"effort":"medium"`) {
			t.Errorf("纯文本默认 medium，且无 additional_tools")
		}
		for _, bad := range []string{`"max_output_tokens"`, `"temperature"`, `"top_p"`, `"stop"`} {
			if strings.Contains(s, bad) {
				t.Errorf("Codex 不该发 %s：%s", bad, s)
			}
		}
		var paths []string
		for _, d := range drops {
			if d.Routine {
				paths = append(paths, d.Path)
			}
		}
		got := strings.Join(paths, ",")
		for _, want := range []string{"max_tokens", "sampling.temperature", "sampling.top_p", "sampling.stop"} {
			if !strings.Contains(got, want) {
				t.Errorf("缺采样参数丢弃 %s：%v", want, paths)
			}
		}
	case "output_format_off":
		if !strings.Contains(s, `"effort":"none"`) || !strings.Contains(s, `"format":{"type":"json_schema"`) ||
			!strings.Contains(s, `"name":"out"`) || !strings.Contains(s, `"strict":true`) {
			t.Errorf("结构化输出和 off→none：%s", s)
		}
	case "multi_turn":
		var reasons []map[string]any
		codexWalk(obj, func(m map[string]any) {
			if m["type"] == "reasoning" {
				reasons = append(reasons, m)
			}
		})
		if len(reasons) != 2 {
			t.Fatalf("应有两条推理项：%v", reasons)
		}
		byEnc := map[string]map[string]any{}
		for _, r := range reasons {
			enc, _ := r["encrypted_content"].(string)
			byEnc[enc] = r
		}
		gen := byEnc["rs1.noid"]
		mid := byEnc["rs1.id"]
		if gen == nil || mid == nil {
			t.Fatalf("推理项密文不对：%v", reasons)
		}
		if id, _ := gen["id"].(string); !strings.HasPrefix(id, "rs_") || id == "rs_mid" {
			t.Errorf("无 id 推理项应生成新 rs_ 编号：%v", gen)
		}
		if mid["id"] != "rs_mid" {
			t.Errorf("带 id 推理项沿用 rs_mid：%v", mid)
		}
		if len(calls) != 2 || calls[0]["call_id"] != "call_1" || calls[1]["call_id"] != "call_2" {
			t.Errorf("工具调用顺序：%v", calls)
		}
		// 结果顺序：call_1 的结果在 call_2 的结果前；每个结果在对应调用之后。
		var outputs []string
		codexWalk(obj, func(m map[string]any) {
			if m["type"] == "function_call_output" {
				if id, ok := m["call_id"].(string); ok {
					outputs = append(outputs, id)
				}
			}
		})
		if len(outputs) != 2 || outputs[0] != "call_1" || outputs[1] != "call_2" {
			t.Errorf("工具结果顺序：%v", outputs)
		}
	}
}

// TestCodexKeepNamesToolChoiceKnownDifference 记录 Batch B 之前的已知差异：keepNames=true 时工具定义和历史调用保留长名，
// 但指定工具的 tool_choice 走共享 ToolChoice，仍用缩短后的名字。这不是协议正确性断言，只锁住现状，以后修时改这里。
func TestCodexKeepNamesToolChoiceKnownDifference(t *testing.T) {
	now := time.Date(2026, 12, 23, 3, 0, 0, 0, time.UTC)
	d := Defaults()
	httpB, _, err := officialRequest(&d, codexByteRequest("keep_names_tool_choice"), newIDs("seed", "node", now, now), true, shapeHTTP, "", "codex_exec", "")
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("t", 70)
	if !strings.Contains(string(httpB.body), `"name":"`+long+`"`) {
		t.Fatalf("工具定义应保留原名：%s", httpB.body)
	}
	if !strings.Contains(string(httpB.body), `"tool_choice":{"name":"`+long[:64]+`","type":"function"}`) {
		t.Fatalf("现状：tool_choice 用缩短名：%s", httpB.body)
	}
}
