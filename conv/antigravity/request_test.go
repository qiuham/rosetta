package antigravity

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

// testPrompt 是合成的资源 agy.prompt（真的原文是官方提示，不进仓库）。
const testPrompt = `{"system":"SYS ws={{workspace}} home={{home}} conv={{conversation_id}}","metadata":"T={{time}}.",` +
	`"settings_change":"M={{model}}.","system_message":"RESTART ts={{timestamp}}","title":"TITLE","workspace":"/home/user/project","home":"/home/user"}`

// testOpts 是第 1 层默认值加合成的资源。
func testOpts(t testing.TB) *Options {
	t.Helper()
	o := Defaults()
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := o.SetResources(map[string][]byte{o.Agy.Prompt: []byte(testPrompt)}); err != nil {
		t.Fatal(err)
	}
	return &o
}

var t0 = time.Date(2026, 11, 24, 4, 58, 36, 0, time.UTC)

func testCtx(t testing.TB, tui bool) *agyCtx {
	o := testOpts(t)
	return &agyCtx{agy: &o.Agy, p: o.Agy.prompt, ids: newIDs("seed-1"), tui: tui, start: t0, now: t0.Add(time.Second), attempt: 1}
}

func encodeWith(t *testing.T, r *ir.Request, x *agyCtx) ([]byte, ir.Dropped) {
	t.Helper()
	b, dropped, err := encodeRequest(r, "proj-1", x)
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(b) {
		t.Fatalf("请求体不是 JSON：%s", b)
	}
	return b, dropped
}

func encode(t *testing.T, r *ir.Request) (map[string]any, ir.Dropped) {
	t.Helper()
	b, d := encodeWith(t, r, testCtx(t, false))
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m, d
}

// encodeBody 生成请求体，去掉 protojson 的空格（逗号后面的），方便按字符串比。
func encodeBody(r *ir.Request) ([]byte, ir.Dropped, error) {
	x := &agyCtx{}
	o := Defaults()
	_ = o.Validate()
	_ = o.SetResources(map[string][]byte{o.Agy.Prompt: []byte(testPrompt)})
	*x = agyCtx{agy: &o.Agy, p: o.Agy.prompt, ids: newIDs("seed-1"), start: t0, now: t0, attempt: 1}
	b, d, err := encodeRequest(r, "proj-1", x)
	if err != nil {
		return nil, d, err
	}
	n, perr := jsonv.Parse(b)
	if perr != nil {
		return nil, d, perr
	}
	return n.AppendCompact(nil), d, nil
}

func js(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func inner(m map[string]any) map[string]any { return m["request"].(map[string]any) }

func userText(s string) ir.Message {
	return ir.Message{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S(s)}}}
}

// agSig 造一个本格式的签名附加信息。
func agSig(sig, model, acct string) ir.Ext {
	known := map[string]json.RawMessage{"thoughtSignature": jsonString(sig)}
	if acct != "" {
		known["acct"] = jsonString(ir.AcctTag(acct))
	}
	return ir.Ext{llm.FormatAntigravity: {Known: known, Model: model}}
}

func whats(d ir.Dropped) string {
	var s []string
	for _, x := range d {
		if !x.Routine {
			s = append(s, x.What)
		}
	}
	return strings.Join(s, ",")
}

// keys 是对象 n 的键，按原文顺序。
func keys(t *testing.T, raw []byte, path ...string) string {
	t.Helper()
	n, err := jsonv.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range path {
		n = n.Get(p)
	}
	var ks []string
	for i := range n.Len() {
		ks = append(ks, n.Key(i))
	}
	return strings.Join(ks, ",")
}

var requestIDRe = regexp.MustCompile(`^agent/([0-9a-f-]{36})/(\d{13})/([0-9a-f-]{36})/(\d+)$`)

func TestEncodeOfficialShape(t *testing.T) {
	r := &ir.Request{Model: "gemini-4-neon-high", MaxTokens: 100,
		System:   []ir.Block{{Kind: ir.KindText, Text: ir.S("甲")}, {Kind: ir.KindText, Text: ir.S("乙")}},
		Messages: []ir.Message{userText("你好")},
		Tools:    []ir.Tool{{Kind: ir.ToolFunction, Name: "Read", Schema: json.RawMessage(`{"type":"object"}`)}}}
	b, _ := encodeWith(t, r, testCtx(t, false))
	if !strings.HasPrefix(string(b), `{"project":"proj-1","requestId":"agent/`) || strings.Contains(string(b), `, "`) {
		t.Errorf("默认照 agy 1.5.18 的紧凑写法：%.120s", b)
	}
	if got := keys(t, b); got != "project,requestId,request,model,userAgent,requestType" {
		t.Errorf("外层的键：%s", got)
	}
	if got := keys(t, b, "request"); got != "contents,systemInstruction,tools,labels,generationConfig,sessionId" {
		t.Errorf("request 的键：%s", got)
	}
	if got := keys(t, b, "request", "labels"); got != "cascade_id,last_step_index,model_enum,request_id,root_cascade_id,"+
		"trajectory_id,trajectory_source,used_claude,used_claude_conservative,used_non_gemini_model" {
		t.Errorf("labels 的键：%s", got)
	}
	checkShapeValues(t, b)
}

// checkShapeValues 查 TestEncodeOfficialShape 的请求体里的值。
func checkShapeValues(t *testing.T, b []byte) {
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	req := inner(m)
	ids := newIDs("seed-1")
	mm := requestIDRe.FindStringSubmatch(m["requestId"].(string))
	if mm == nil || mm[1] != ids.cascade || mm[2] != "1795496317000" || mm[3] != ids.traj || mm[4] != "1" {
		t.Errorf("requestId：%v", m["requestId"])
	}
	wantLabels := map[string]any{"cascade_id": ids.cascade, "root_cascade_id": ids.cascade, "trajectory_id": ids.traj,
		"request_id": ids.traj + "-0", "last_step_index": "0", "model_enum": "MODEL_PLACEHOLDER_M532", "used_claude": "false",
		"trajectory_source":        "CORTEX_TRAJECTORY_SOURCE_CLI",
		"used_claude_conservative": "false", "used_non_gemini_model": "false"}
	if got := js(t, req["labels"]); got != js(t, wantLabels) {
		t.Errorf("labels：%s", got)
	}
	if got := js(t, req["generationConfig"]); got != `{"maxOutputTokens":262144,"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"HIGH"}}` {
		t.Errorf("生成参数照模型目录，不看客户端：%s", got)
	}
	if req["sessionId"] != ids.session || m["userAgent"] != "antigravity" || m["requestType"] != "agent" || req["toolConfig"] != nil {
		t.Errorf("sessionId、userAgent、requestType、没有 toolConfig：%v", m)
	}
	if got := js(t, req["systemInstruction"]); got != `{"parts":[{"text":"SYS ws=/home/user/project home=/home/user conv=`+ids.cascade+`"}],"role":"user"}` {
		t.Errorf("系统提示是官方原文，随会话变的值填进去：%s", got)
	}
	if got := js(t, req["tools"]); got != `[{"functionDeclarations":[{"name":"Read","parameters":{"type":"OBJECT"}}]}]` {
		t.Errorf("工具：%s", got)
	}
}

func TestEncodeUserTurns(t *testing.T) {
	r := &ir.Request{Model: "gemini-4-neon-high",
		System: []ir.Block{{Kind: ir.KindText, Text: ir.S("规矩")}},
		Messages: []ir.Message{
			{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("问一")}, {Kind: ir.KindText, Text: ir.S("(no content)")},
				{Kind: ir.KindText, Text: ir.S("补充")}}},
			{Role: ir.RoleSystem, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S(" - Primary working directory: /home/u1/proj\n")}}},
			{Role: ir.RoleAssistant, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("答一")}}},
			userText("问二"),
		}}
	d := Defaults().Agy
	note := d.ClientNote + "\n<" + d.ClientTag + ">\n规矩\n\n - Primary working directory: /home/u1/proj\n\n</" + d.ClientTag + ">\n"
	first := note + "<USER_REQUEST>\n问一\n\n补充\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nT=" + t0.Local().Format(time.RFC3339) +
		".\n</ADDITIONAL_METADATA>\n<USER_SETTINGS_CHANGE>\nM=Gemini 4 Neon (High).\n</USER_SETTINGS_CHANGE>"
	second := "<USER_REQUEST>\n问二\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\nT=" + t0.Local().Format(time.RFC3339) + ".\n</ADDITIONAL_METADATA>"
	for _, tui := range []bool{false, true} {
		x := testCtx(t, tui)
		b, _ := encodeWith(t, r.Clone(), x)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		cs := inner(m)["contents"].([]any)
		want := []string{
			js(t, map[string]any{"role": "user", "parts": []any{map[string]any{"text": first}}}),
			`{"parts":[{"text":"答一"}],"role":"model"}`,
			js(t, map[string]any{"role": "user", "parts": []any{map[string]any{"text": second}}}),
		}
		if !tui {
			want = append(want, `{"parts":[{"text":"RESTART ts=2026-11-24T04:58:36Z"}],"role":"user"}`)
		}
		if len(cs) != len(want) {
			t.Fatalf("交互式 %v：%d 项：%s", tui, len(cs), js(t, cs))
		}
		for i := range want {
			if got := js(t, cs[i]); got != want[i] {
				t.Errorf("交互式 %v 第 %d 项：\n%s\n想要\n%s", tui, i, got, want[i])
			}
		}
		step := len(want)
		mm := requestIDRe.FindStringSubmatch(m["requestId"].(string))
		lb := inner(m)["labels"].(map[string]any)
		if mm[4] != itoa(step) || lb["last_step_index"] != itoa(step-1) || lb["request_id"] != x.ids.traj+"-1" ||
			lb["last_execution_id"] != uuidOf("seed-1", "execution\x000") {
			t.Errorf("交互式 %v：步号 %s、labels %v", tui, mm[4], lb)
		}
		if !strings.Contains(js(t, inner(m)["systemInstruction"]), "ws=/home/u1/proj home=/home/u1 ") {
			t.Errorf("工作目录取客户端的：%s", js(t, inner(m)["systemInstruction"]))
		}
		if len(x.state.T) != 2 || x.state.T[0] != t0.Unix() {
			t.Errorf("新状态记两个回合的时刻：%+v", x.state)
		}
	}
}

func TestEncodeTurnTimes(t *testing.T) {
	r := &ir.Request{Model: "gemini-4-neon-high", Messages: []ir.Message{userText("问一"),
		{Role: ir.RoleAssistant, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("答")}}}, userText("问二")}}
	x := testCtx(t, true)
	earlier := t0.Add(-time.Hour)
	x.prev = agyState{T: []int64{earlier.Unix()}, H: []uint64{turnDigest(&r.Messages[0])}}
	b, _ := encodeWith(t, r, x)
	if !strings.Contains(string(b), "T="+earlier.Local().Format(time.RFC3339)) || !strings.Contains(string(b), "T="+t0.Local().Format(time.RFC3339)) {
		t.Errorf("记下的回合用记下的时刻，新回合用这次的：%s", b)
	}
	x = testCtx(t, true)
	x.prev = agyState{T: []int64{earlier.Unix()}, H: []uint64{1}}
	b, _ = encodeWith(t, r, x)
	if strings.Contains(string(b), earlier.Local().Format(time.RFC3339)) {
		t.Errorf("对不上的回合用这次的时刻：%s", b)
	}
	if s := parseState([]byte(`{"t":[1],"h":[]}`)); len(s.T) != 0 {
		t.Error("坏的状态当没有")
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

func TestEncodeAttemptStep(t *testing.T) {
	x := testCtx(t, false)
	x.attempt = 3
	b, _ := encodeWith(t, &ir.Request{Model: "gemini-4-argon-medium", Messages: []ir.Message{userText("x")}}, x)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	lb := inner(m)["labels"].(map[string]any)
	if !strings.HasSuffix(m["requestId"].(string), "/3") || lb["last_step_index"] != "2" || lb["request_id"] != x.ids.traj+"-0" {
		t.Errorf("第 3 次尝试：步号 3（p-prod 样本）：%v %v", m["requestId"], lb)
	}
	if got := js(t, inner(m)["generationConfig"]); got != `{"maxOutputTokens":65536,"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"MEDIUM"}}` {
		t.Errorf("argon-medium 的生成参数：%s", got)
	}
}

func TestEncodeUnknownModel(t *testing.T) {
	m, _ := encode(t, &ir.Request{Model: "claude-x", Messages: []ir.Message{userText("x")}})
	lb := inner(m)["labels"].(map[string]any)
	if lb["model_enum"] != unknownEnum || lb["used_claude"] != "true" || lb["used_non_gemini_model"] != "true" || inner(m)["generationConfig"] != nil {
		t.Errorf("模型目录里没有的模型：%v %v", lb, inner(m)["generationConfig"])
	}
}

func TestEncodeThinkingSignatures(t *testing.T) {
	const model = "gemini-4-neon-high"
	think := func(sig ir.Ext) ir.Block { return ir.Block{Kind: ir.KindThinking, Text: ir.S("想"), Ext: sig} }
	claudeSig := ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"signature": jsonString("EqQB")}}}
	cases := []struct {
		name string
		b    ir.Block
		part string // 空串表示整块丢掉
		why  string
	}{
		{"同模型同账号", think(agSig("S1", model, "ag01")), `{"text":"想","thought":true,"thoughtSignature":"S1"}`, ""},
		{"没有账号标记", think(agSig("S1", model, "")), `{"text":"想","thought":true,"thoughtSignature":"S1"}`, ""},
		{"另一个模型", think(agSig("S1", "gemini-other", "ag01")), "", "签名来自另一个模型"},
		{"另一个账号", think(agSig("S1", model, "ag02")), "", "签名来自另一个账号"},
		{"真 Claude 签名", think(claudeSig), "", "签名来自别家格式"},
		{"空文字", ir.Block{Kind: ir.KindThinking, Ext: agSig("S1", model, "ag01")}, `{"thought":true,"thoughtSignature":"S1"}`, ""},
	}
	for _, c := range cases {
		r := &ir.Request{Model: model, Account: "ag01", Messages: []ir.Message{
			userText("问"), {Role: ir.RoleAssistant, Blocks: []ir.Block{c.b, {Kind: ir.KindText, Text: ir.S("答")}}},
		}}
		b, dropped, err := encodeBody(r)
		if err != nil {
			t.Fatal(err)
		}
		if c.part != "" && !strings.Contains(string(b), `"parts":[`+c.part+`,{"text":"答"}]`) {
			t.Errorf("%s：%s", c.name, b)
		}
		if c.part == "" && (strings.Contains(string(b), `"thought"`) || whats(dropped) != "thinking.signature" || dropped[0].Reason != c.why) {
			t.Errorf("%s：要整块丢掉，原因 %s；%s %v", c.name, c.why, b, dropped)
		}
	}
}

func TestEncodeTextSignature(t *testing.T) {
	r := &ir.Request{Model: "gemini-x", Account: "ag01", Messages: []ir.Message{
		userText("问"),
		{Role: ir.RoleAssistant, Blocks: []ir.Block{
			{Kind: ir.KindText, Text: ir.S("甲"), Ext: agSig("T1", "gemini-x", "ag01")},
			{Kind: ir.KindText, Text: ir.S("乙"), Ext: agSig("T2", "gemini-y", "ag01")},
		}},
	}}
	m, dropped := encode(t, r)
	got := js(t, inner(m)["contents"].([]any)[1])
	if got != `{"parts":[{"text":"甲","thoughtSignature":"T1"},{"text":"乙"}],"role":"model"}` {
		t.Errorf("文字上的签名：%s", got)
	}
	if whats(dropped) != "text.signature" {
		t.Errorf("丢弃：%v", dropped)
	}
}

func toolTurn(sig ir.Ext) []ir.Message {
	return []ir.Message{
		userText("读文件"),
		{Role: ir.RoleAssistant, Blocks: []ir.Block{{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "toolu_1", Name: "Read", Input: json.RawMessage(` {"file_path": "/a b"} `)}, Ext: sig}}},
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "toolu_1", Content: []ir.Block{
			{Kind: ir.KindText, Text: ir.S("第一行")}, {Kind: ir.KindText, Text: ir.S("第二行")},
			{Kind: ir.KindImage, Media: &ir.Media{MediaType: "image/png", Data: ir.S("iVBOR")}},
		}}}}},
	}
}

func TestEncodeToolCallGemini(t *testing.T) {
	r := &ir.Request{Model: "gemini-x", Account: "ag01", Messages: toolTurn(nil),
		Tools: []ir.Tool{{Kind: ir.ToolFunction, Name: "Read", Schema: json.RawMessage(`{"type":"object","properties":{"file_path":{"type":"string"}},"required":["file_path"]}`)}}}
	m, dropped := encode(t, r)
	cs := inner(m)["contents"].([]any)
	if got := js(t, cs[1]); got != `{"parts":[{"functionCall":{"args":{"file_path":"/a b"},"id":"toolu_1","name":"Read"},"thoughtSignature":"skip_thought_signature_validator"}],"role":"model"}` {
		t.Errorf("Gemini 模型没有签名的工具调用补 dummy：%s", got)
	}
	want := `{"parts":[{"functionResponse":{"id":"toolu_1","name":"Read","parts":[{"inlineData":{"data":"iVBOR","mimeType":"image/png"}}],"response":{"output":"第一行\n第二行"}}}],"role":"model"}`
	if got := js(t, cs[2]); got != want {
		t.Errorf("工具结果照 agy 放在 model 一项、写 output：%s", got)
	}
	if whats(dropped) != "" {
		t.Errorf("本来就没有签名时补 dummy，不记丢弃：%+v", dropped)
	}
	if got := js(t, inner(m)["tools"]); got != `[{"functionDeclarations":[{"name":"Read","parameters":{"properties":{"file_path":{"type":"STRING"}},"required":["file_path"],"type":"OBJECT"}}]}]` {
		t.Errorf("工具：%s", got)
	}
	if lb := inner(m)["labels"].(map[string]any); lb["last_step_index"] != "2" || lb["request_id"] != newIDs("seed-1").traj+"-1" {
		t.Errorf("工具结果之后：步号 3（p-unset/tool/024）：%v", lb)
	}
}

func TestEncodeToolCallSignatures(t *testing.T) {
	// 能用的签名照带；另一个账号的：Gemini 换 dummy，Claude 不带。
	r := &ir.Request{Model: "gemini-x", Account: "ag01", Messages: toolTurn(agSig("F1", "gemini-x", "ag01"))}
	b, _, _ := encodeBody(r)
	if !strings.Contains(string(b), `"name":"Read","args":{"file_path":"/a b"}},"thoughtSignature":"F1"}`) {
		t.Errorf("同账号的签名：%s", b)
	}
	r = &ir.Request{Model: "gemini-x", Account: "ag01", Messages: toolTurn(agSig("F1", "gemini-x", "ag02"))}
	b, d, _ := encodeBody(r)
	if !strings.Contains(string(b), `"thoughtSignature":"skip_thought_signature_validator"`) || whats(d) != "tool_use.signature" {
		t.Errorf("另一个账号的签名换 dummy：%s %+v", b, d)
	}
	r = &ir.Request{Model: "claude-opus-4-5", Account: "ag01", Messages: toolTurn(agSig("F1", "gemini-x", "ag01"))}
	b, d, _ = encodeBody(r)
	if strings.Contains(string(b), "thoughtSignature") || whats(d) != "tool_use.signature" {
		t.Errorf("Claude 模型不带用不了的签名：%s %+v", b, d)
	}
	r = &ir.Request{Model: "claude-opus-4-5", Messages: toolTurn(nil)}
	if b, d, _ = encodeBody(r); strings.Contains(string(b), "thoughtSignature") || whats(d) != "" {
		t.Errorf("Claude 模型没有签名就不带，也不记丢弃：%s %+v", b, d)
	}
}

func TestEncodeToolResultError(t *testing.T) {
	r := &ir.Request{Model: "gemini-x", Messages: []ir.Message{
		{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "x9", IsError: true,
			Content: []ir.Block{{Kind: ir.KindText, Text: ir.S("exit 1")}}}}, {Kind: ir.KindText, Text: ir.S("旁注")}}},
	}}
	m, dropped := encode(t, r)
	if got := js(t, inner(m)["contents"]); got != `[{"parts":[{"functionResponse":{"id":"x9","name":"x9","response":{"output":"exit 1"}}}],"role":"model"},`+
		`{"parts":[{"text":"旁注"}],"role":"user"}]` {
		t.Errorf("出错也写 output，找不到调用时用编号当名字；同一条消息里的文字另一项：%s", got)
	}
	if whats(dropped) != "function_response.name" {
		t.Errorf("丢弃：%+v", dropped)
	}
}

func TestEncodeClaudeStripsThinking(t *testing.T) {
	r := &ir.Request{Model: "claude-opus-5-5-high", Messages: []ir.Message{userText("问"), {Role: ir.RoleAssistant, Blocks: []ir.Block{
		{Kind: ir.KindThinking, Text: ir.S("想"), Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"signature": jsonString("Eq")}}}},
		{Kind: ir.KindText, Text: ir.S("答")}}}, userText("再问")}}
	m, dropped := encode(t, r)
	if got := js(t, inner(m)["generationConfig"]); got != `{"maxOutputTokens":128000}` {
		t.Errorf("丢过思考块就不开思考：%s", got)
	}
	if whats(dropped) != "thinking.signature,thinking" {
		t.Errorf("丢弃：%v", whats(dropped))
	}
}

func TestEncodeUnsentParams(t *testing.T) {
	temp, topP, par := 0.5, 0.9, true
	r := &ir.Request{Model: "gemini-x", MaxTokens: 100, Sampling: ir.Sampling{Temperature: &temp, TopP: &topP, Stop: []string{"END"}},
		Thinking: ir.Thinking{Mode: ir.ThinkBudget, Budget: 9}, ToolChoice: ir.ToolChoice{Mode: "any"},
		ParallelTools: &par, OutputFormat: json.RawMessage(`{"type":"object"}`), Messages: []ir.Message{userText("x")}}
	m, dropped := encode(t, r)
	if inner(m)["generationConfig"] != nil {
		t.Errorf("客户端的生成参数不发：%v", inner(m)["generationConfig"])
	}
	var routine []string
	for _, d := range dropped {
		if d.Routine {
			routine = append(routine, d.What)
		}
	}
	if whats(dropped) != "output_format" || strings.Join(routine, ",") != "max_tokens,thinking,temperature,top_p,stop,tool_choice,parallel_tools" {
		t.Errorf("丢弃：%v；按设计的：%v", whats(dropped), routine)
	}
}

func TestEncodeLongToolNames(t *testing.T) {
	long := "mcp__" + strings.Repeat("server", 10) + "__search_documents_by_keyword"
	r := &ir.Request{Model: "gemini-x",
		Tools: []ir.Tool{{Kind: ir.ToolFunction, Name: long}},
		Messages: []ir.Message{userText("x"), {Role: ir.RoleAssistant, Blocks: []ir.Block{{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: "t1", Name: long, Input: json.RawMessage(`{}`)}}}},
			{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindToolResult, ToolResult: &ir.ToolResult{ToolUseID: "t1"}}}}}}
	b, _, err := encodeBody(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), long) || strings.Count(string(b), `"mcp__search_documents_by_keyword"`) != 3 {
		t.Errorf("长名字要换成短名（工具表、调用、结果）：%s", b)
	}
	if r.ToolNames["mcp__search_documents_by_keyword"] != long {
		t.Errorf("反向表：%v", r.ToolNames)
	}
}

func TestEncodeDropsAndErrors(t *testing.T) {
	r := &ir.Request{Model: "m", Tools: []ir.Tool{{Kind: ir.ToolWebSearch, Name: "web_search"}}}
	if _, _, err := encodeBody(r); !errors.Is(err, ErrWebSearch) {
		t.Fatalf("网页搜索工具：%v", err)
	}
	r = &ir.Request{Model: "gemini-x",
		Tools: []ir.Tool{{Kind: ir.ToolOpaque, Name: "computer"}},
		Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{
			{Kind: ir.KindImage, Media: &ir.Media{URL: "https://example.com/a.png"}},
			{Kind: ir.KindText, Text: ir.S("看图"), Ext: ir.Ext{llm.FormatClaude: {Known: map[string]json.RawMessage{"cache_control": json.RawMessage(`{}`), "citations": json.RawMessage(`[]`)}}}},
		}}}}
	m, dropped := encode(t, r)
	if whats(dropped) != "claude.citations,block.image,tool.opaque" {
		t.Errorf("丢弃：%v", whats(dropped))
	}
	if inner(m)["tools"] != nil {
		t.Error("没有函数工具时不写 tools")
	}
}

func TestEncodeCheckpoint(t *testing.T) {
	x := testCtx(t, true)
	r := &ir.Request{Model: "claude-opus-5-5", Messages: []ir.Message{userText(titlePrefix + "记住 391" + titleSuffix + "\n\nWrite the title…")}}
	text, media := titleText(r)
	if text != "记住 391" || media != nil {
		t.Fatalf("起标题只取 <session> 里的原话：%q", text)
	}
	b := encodeCheckpoint("proj-1", "gemini-3.5-flash-lite", x, text, media, "req-1")
	if !json.Valid(b) || keys(t, b) != "project,requestId,request,model,userAgent,requestType" || keys(t, b, "request") != "contents,systemInstruction,generationConfig,sessionId" {
		t.Fatalf("起标题请求的结构：%s", b)
	}
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if m["requestId"] != "checkpoint/"+uuidOf("seed-1", "checkpoint\x00req-1") || m["requestType"] != "checkpoint" || m["model"] != "gemini-3.5-flash-lite" ||
		inner(m)["sessionId"] != x.ids.session {
		t.Errorf("编号、类别、模型、sessionId 和对话相同：%v", m)
	}
	if got := js(t, inner(m)["contents"]); got != `[{"parts":[{"text":"记住 391"}],"role":"user"}]` {
		t.Errorf("contents：%s", got)
	}
	if got := js(t, inner(m)["generationConfig"]); got != `{"thinkingConfig":{"includeThoughts":true,"thinkingLevel":"LOW"}}` {
		t.Errorf("generationConfig：%s", got)
	}
	if got := js(t, inner(m)["systemInstruction"]); got != `{"parts":[{"text":"TITLE"}],"role":"user"}` {
		t.Errorf("systemInstruction：%s", got)
	}
}

func TestProtoSpace(t *testing.T) {
	got := string(protoSpace([]byte(`{"a":"x,y","b":"q\"\\",`), []byte(`"c":[1,2,{"d":"\\\","}]}`)))
	if got != `{"a":"x,y", "b":"q\"\\", "c":[1, 2, {"d":"\\\","}]}` {
		t.Errorf("字符串里的逗号不加空格：%s", got)
	}
}

// TestJSONStyle：agy.json_style 为 spaced 时逗号后面一个空格（1.5.16），compact 时没有；起标题请求一样。
func TestJSONStyle(t *testing.T) {
	r := &ir.Request{Model: "gemini-4-neon-high", Messages: []ir.Message{userText("a,b")}}
	for style, want := range map[string]bool{styleSpaced: true, styleCompact: false} {
		x := testCtx(t, false)
		x.agy.JSONStyle = style
		b, _ := encodeWith(t, r, x)
		c := encodeCheckpoint("proj-1", "gemini-4-neon-high", x, "a,b", nil, "r1")
		for _, body := range [][]byte{b, c} {
			if strings.Contains(string(body), `, "`) != want || strings.Contains(string(body), `,"`) == want || !json.Valid(body) {
				t.Errorf("%s：%.80s", style, body)
			}
		}
	}
}

// TestExtraLabels：agy.labels 和算出来的键一起按键名排；值为空的不写；和算出来的键重名时报错。
func TestExtraLabels(t *testing.T) {
	x := testCtx(t, false)
	x.agy.Labels = map[string]string{"a_first": "1", "m_mid": "2", "zz_last": "3", "trajectory_source": ""}
	b, _ := encodeWith(t, &ir.Request{Model: "gemini-4-neon-high", Messages: []ir.Message{userText("hi")}}, x)
	if got := keys(t, b, "request", "labels"); got != "a_first,cascade_id,last_step_index,m_mid,model_enum,request_id,root_cascade_id,"+
		"trajectory_id,used_claude,used_claude_conservative,used_non_gemini_model,zz_last" {
		t.Errorf("labels 的键：%s", got)
	}
	for _, k := range []string{"used_claude", ""} {
		a := testOpts(t).Agy
		a.Labels = map[string]string{k: "x"}
		if a.validate() == nil {
			t.Errorf("键 %q 要报错", k)
		}
	}
	a := testOpts(t).Agy
	a.JSONStyle = "pretty"
	if a.validate() == nil {
		t.Error("json_style 写错要报错")
	}
}

func TestIDs(t *testing.T) {
	re := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	a, b := newIDs("s1"), newIDs("s2")
	if !re.MatchString(a.cascade) || !re.MatchString(a.traj) || a.cascade == a.traj || a.cascade == b.cascade {
		t.Errorf("编号：%+v %+v", a, b)
	}
	if newIDs("s1") != a {
		t.Error("同一个种子编号相同")
	}
	if !regexp.MustCompile(`^-?[0-9]{1,19}$`).MatchString(a.session) {
		t.Errorf("sessionId：%s", a.session)
	}
}

func TestHomeOf(t *testing.T) {
	for ws, want := range map[string]string{"/home/alice/x/y": "/home/alice", "/root/p": "/root", "/Users/a/b": "/Users/a", "/tmp/x": "DEF", "/home": "DEF"} {
		if got := homeOf(ws, "DEF"); got != want {
			t.Errorf("%s：%s", ws, got)
		}
	}
}

func TestParsePromptErrors(t *testing.T) {
	for _, bad := range []string{`[]`, `{"system":"x"}`, strings.Replace(testPrompt, "{{time}}", "{{when}}", 1), strings.Replace(testPrompt, "{{time}}", "{{time", 1)} {
		if _, err := parsePrompt([]byte(bad)); err == nil {
			t.Errorf("要报错：%s", bad)
		}
	}
}

// parsePrompt 读资源再解析（测试用）。
func parsePrompt(b []byte) (*prompt, error) {
	r, err := readPrompt(b)
	if err != nil {
		return nil, err
	}
	return (&PromptText{}).parse(*r)
}

// TestEffortModel：agy 企业网关把 Gemini 模型名的档位拆成 reasoning_effort 发；按目录合回完整模型名。
// 已经完整的名字、思考关掉、合出来的名字不在目录里时都不改；model_map 映射到别的模型族时不劫持。
func TestEffortModel(t *testing.T) {
	a := Defaults().Agy
	ad := func(e string) ir.Thinking { return ir.Thinking{Mode: ir.ThinkAdaptive, Effort: ir.Effort(e)} }
	for _, c := range []struct {
		orig, mapped string
		th           ir.Thinking
		want         string
	}{
		{"gemini-4-neon", "gemini-4-neon", ad("high"), "gemini-4-neon-high"},
		{"gemini-4-neon", "gemini-4-neon", ad("low"), "gemini-4-neon-low"},
		{"gemini-4-neon", "gemini-4-neon", ad("xhigh"), "gemini-4-neon-xhigh"},
		{"gemini-4-neon", "gemini-4-neon", ir.Thinking{}, "gemini-4-neon"},                                 // 没有档位：不改
		{"gemini-4-neon", "gemini-4-neon", ir.Thinking{Mode: ir.ThinkOff, Effort: "low"}, "gemini-4-neon"}, // 思考关掉：不改
		{"gemini-4-neon-high", "gemini-4-neon-high", ad("low"), "gemini-4-neon-high"},                      // 已是完整名：不改
		{"gemini-4-neon", "gemini-4-neon-high", ad("low"), "gemini-4-neon-low"},                            // 同族默认映射：按档位换
		{"gemini-4-neon", "gemini-4-neon-high", ir.Thinking{}, "gemini-4-neon-high"},                       // 没档位：用映射
		{"gemini-4-neon", "gemini-4-carbon-high", ad("low"), "gemini-4-carbon-high"},                       // 跨族映射：不劫持
		{"claude-opus-5-5", "gemini-4-neon-high", ad("low"), "gemini-4-neon-high"},                         // 跨族映射：不劫持
		{"gemini-4-neon", "gemini-4-neon-high", ad("max"), "gemini-4-neon-high"},                           // 目录里没有这个档位：用映射
		{"unknown-model", "unknown-model", ad("high"), "unknown-model"},
	} {
		if got := a.effortModel(c.orig, c.mapped, c.th, nil); got != c.want {
			t.Errorf("%s → %s + %+v：得 %s，要 %s", c.orig, c.mapped, c.th, got, c.want)
		}
	}
}

// TestServes：换出来的档位模型要过号的模型清单、白名单和排除模型。
func TestServes(t *testing.T) {
	a := &plugin.Attempt{NodeAttrs: plugin.Attrs{llm.AttrModels: "gemini-4-neon-high,gemini-4-neon-low"}}
	o := Defaults()
	if !o.serves("gemini-4-neon-high", a) || o.serves("gemini-4-neon-medium", a) {
		t.Fatal("按号的模型清单")
	}
	o.ExcludeModels = []string{"*-low"}
	if o.serves("gemini-4-neon-low", a) {
		t.Fatal("排除模型要拦住")
	}
	o = Defaults()
	o.Models = []string{"gemini-4-neon-*"}
	if !o.serves("gemini-4-neon-xhigh", a) {
		t.Fatal("写了白名单按白名单")
	}
}
