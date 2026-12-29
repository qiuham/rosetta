package responses

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"rosetta/sdk/convert"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// DecodeRequest：客户端的 Responses 请求 → 中间格式（plan-features.md 9.6）。
//
//	instructions、开头的 system/developer 消息  → System（中途的 system/developer 消息 → system 角色的消息）
//	message（input_text、output_text、refusal、input_image、input_file） → 文字、图片、文件块；assistant 消息的 phase 记在文字块上
//	reasoning                                  → 思考块；encrypted_content 是 rs1. 包时拆开放回 Ext[包里的格式]，否则进 Ext[responses]
//	function_call、function_call_output         → tool_use、tool_result
//	别的输入项（custom_tool_call、item_reference 等） → opaque 块，整项放进 Ext[responses].Known
//	tools 的 function、web_search(_preview)、别的 → ToolFunction、ToolWebSearch、ToolOpaque
//	reasoning.effort                           → Thinking（none 是 off，别的是 adaptive 加档位）
//	text.format（json_schema）                  → OutputFormat
//
// 相邻的同一角色的输入项并成一条消息：reasoning、function_call 跟着前面的 assistant 消息，
// function_call_output 跟着 user 消息（Anthropic 要求工具调用和结果在相邻的两条消息里，照 sub2api mergeConsecutiveMessages）。
// 输入项自己的 id、status 不进中间格式：store=false 时上游不认这些编号（sub2api filterCodexInput 也删）。
// 直接读 server 解析好的树：文字引用原文（ir.StrOf）。返回的错误是客户端的错（回 400）。
func (Codec) DecodeRequest(body jsonv.Body, h convert.Header) (*ir.Request, error) {
	n, err := topObject(body)
	if err != nil {
		return nil, err
	}
	r := &ir.Request{}
	if r.Model, err = requestModel(n); err != nil {
		return nil, err
	}
	d := &reqDecoder{n: n, r: r}
	for i := range n.Len() {
		if err := d.top(n.Key(i), n.Index(i)); err != nil {
			return nil, err
		}
	}
	if !d.hasInput {
		return nil, errors.New("请求缺少 input")
	}
	r.SessionCands = sessionCands(n, h)
	r.Ext = d.topExt.ext()
	return r, nil
}

// topKnown 是顶层里 responses 格式懂、中间格式没有的字段，进 Ext[responses].Known。其余不认识的进 Unknown。
var topKnown = map[string]bool{
	"store": true, "include": true, "prompt_cache_key": true, "metadata": true, "user": true, "truncation": true,
	"service_tier": true, "background": true, "prompt_cache_retention": true, "safety_identifier": true,
	"stream_options": true, "max_tool_calls": true, "top_logprobs": true, "conversation": true, "prompt": true,
	"context_management": true, "client_metadata": true, "previous_response_id": true,
}

// reqDecoder 是一次 DecodeRequest 的状态。
type reqDecoder struct {
	n        *jsonv.Node // 请求体
	r        *ir.Request
	topExt   extb // 顶层的 Ext[responses]
	hasInput bool
	started  bool      // input 里出现过不是 system/developer 的项：之后的 system/developer 消息不再算系统提示
	sigs     []sigOnly // 只有签名的思考块，读完 input 后挂到相邻的块上
}

func (d *reqDecoder) top(k string, v *jsonv.Node) error {
	var err error
	switch k {
	case "model":
	case "stream":
		d.r.Stream, err = optBool(d.n, "stream")
	case "instructions":
		err = d.instructions(v)
	case "input":
		d.hasInput = true
		err = d.input(v)
	case "tools":
		err = d.tools(v)
	case "tool_choice":
		d.toolChoice(v)
	case "parallel_tool_calls":
		if v.Kind() == jsonv.KindBool {
			b := v.Bool()
			d.r.ParallelTools = &b
		}
	default:
		err = d.param(k, v)
	}
	return err
}

// param 读思考、结构化输出、采样参数；别的字段进 Ext[responses]。
func (d *reqDecoder) param(k string, v *jsonv.Node) error {
	var err error
	switch k {
	case "reasoning":
		err = d.reasoning(v)
	case "text":
		err = d.text(v)
	case "max_output_tokens":
		d.r.MaxTokens, err = intOf(v, "max_output_tokens")
	case "temperature":
		d.r.Sampling.Temperature, err = floatOf(v, "temperature")
	case "top_p":
		d.r.Sampling.TopP, err = floatOf(v, "top_p")
	default:
		d.topExt.put(topKnown[k], k, v)
	}
	return err
}

// instructions 是系统提示的第一段。
func (d *reqDecoder) instructions(v *jsonv.Node) error {
	switch v.Kind() {
	case jsonv.KindString:
		if !ir.StrOf(v).IsEmpty() {
			d.r.System = append(d.r.System, ir.Block{Kind: ir.KindText, Text: ir.StrOf(v)})
		}
	case jsonv.KindNull:
	default:
		return errors.New("请求.instructions 应该是字符串")
	}
	return nil
}

// ---- input ----

func (d *reqDecoder) input(v *jsonv.Node) error {
	switch v.Kind() {
	case jsonv.KindString:
		d.add(ir.RoleUser, ir.Block{Kind: ir.KindText, Text: ir.StrOf(v)})
		return nil
	case jsonv.KindArray:
	default:
		return errors.New("请求.input 应该是字符串或数组")
	}
	for i := range v.Len() {
		if err := d.item(v.Index(i), i); err != nil {
			return err
		}
	}
	d.attachSigOnly()
	return nil
}

// itemSkip 是输入项里不进中间格式的字段：结构字段，和上游不认的编号（见 DecodeRequest）。
var itemSkip = map[string]bool{"type": true, "id": true, "status": true}

func (d *reqDecoder) item(n *jsonv.Node, i int) error {
	if n.Kind() != jsonv.KindObject {
		return fmt.Errorf("input[%d] 应该是 JSON 对象", i)
	}
	typ := StrField(n, "type")
	if typ == "" && n.Get("role") != nil {
		typ = "message" // 简写的消息项不带 type
	}
	switch typ {
	case "message":
		return d.message(n, i)
	case "reasoning":
		return d.reasoningItem(n, i)
	case "function_call":
		d.started = true
		d.add(ir.RoleAssistant, ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{
			ID: firstNonEmpty(StrField(n, "call_id"), StrField(n, "id")), Name: StrField(n, "name"), Input: argsJSON(n.Get("arguments")),
		}, Ext: d.leftover(n, "call_id", "name", "arguments")})
	case "function_call_output":
		d.started = true
		tr := &ir.ToolResult{ToolUseID: StrField(n, "call_id")}
		var err error
		if tr.Content, err = outputBlocks(n.Get("output"), i); err != nil {
			return err
		}
		d.add(ir.RoleUser, ir.Block{Kind: ir.KindToolResult, ToolResult: tr, Ext: d.leftover(n, "call_id", "output")})
	default:
		d.started = true
		role := ir.RoleAssistant
		if strings.HasSuffix(typ, "_output") {
			role = ir.RoleUser
		}
		d.add(role, opaqueOf(n, "item"))
	}
	return nil
}

// leftover 把输入项里没读的字段放进 Ext[responses].Unknown（itemSkip 里的除外）。
func (d *reqDecoder) leftover(n *jsonv.Node, read ...string) ir.Ext {
	var e extb
	for j := range n.Len() {
		k := n.Key(j)
		if !itemSkip[k] && !contains(read, k) {
			e.put(false, k, n.Index(j))
		}
	}
	return e.ext()
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// add 把一个块放进对话：和最后一条消息同一角色就并进去，否则开一条新消息。
func (d *reqDecoder) add(role ir.Role, bs ...ir.Block) {
	if n := len(d.r.Messages); n > 0 && d.r.Messages[n-1].Role == role {
		d.r.Messages[n-1].Blocks = append(d.r.Messages[n-1].Blocks, bs...)
		return
	}
	d.r.Messages = append(d.r.Messages, ir.Message{Role: role, Blocks: bs})
}

func (d *reqDecoder) message(n *jsonv.Node, i int) error {
	role := StrField(n, "role")
	blocks, err := contentBlocks(n.Get("content"), i, role == string(ir.RoleAssistant), StrField(n, "phase"))
	if err != nil {
		return err
	}
	if ext := d.leftover(n, "role", "content", "phase"); ext != nil && len(blocks) > 0 {
		blocks[0].Ext = mergeExt(blocks[0].Ext, ext)
	}
	switch role {
	case "system", "developer":
		if !d.started {
			d.r.System = append(d.r.System, blocks...)
			return nil
		}
		d.add(ir.RoleSystem, blocks...)
	case "user", "assistant":
		d.started = true
		d.add(ir.Role(role), blocks...)
	default:
		return fmt.Errorf("input[%d].role 不认识：%q", i, role)
	}
	return nil
}

// contentBlocks 读消息的 content：字符串，或内容部分的数组。assistant 消息的文字块带 phase。
func contentBlocks(v *jsonv.Node, i int, assistant bool, phase string) ([]ir.Block, error) {
	if v == nil || v.Kind() == jsonv.KindNull {
		return nil, nil
	}
	if v.Kind() == jsonv.KindString {
		return []ir.Block{textOf(v, assistant, phase)}, nil
	}
	if v.Kind() != jsonv.KindArray {
		return nil, fmt.Errorf("input[%d].content 应该是字符串或数组", i)
	}
	out := make([]ir.Block, 0, v.Len())
	for j := range v.Len() {
		p := v.Index(j)
		if p.Kind() != jsonv.KindObject {
			return nil, fmt.Errorf("input[%d].content[%d] 应该是 JSON 对象", i, j)
		}
		out = append(out, partBlock(p, assistant, phase))
	}
	return out, nil
}

// textOf 是一段文字的块。assistant 的文字带 phase。
func textOf(v *jsonv.Node, assistant bool, phase string) ir.Block {
	b := ir.Block{Kind: ir.KindText, Text: ir.StrOf(v)}
	if assistant {
		b.Phase = phase
	}
	return b
}

// 内容部分里中间格式没有的、responses 格式懂的字段。
var partKnown = map[string]bool{"annotations": true, "logprobs": true, "detail": true, "filename": true}

// partBlock 读一个内容部分。不认识的种类变成 opaque 块（整个部分放进 Ext[responses].Known）。
func partBlock(p *jsonv.Node, assistant bool, phase string) ir.Block {
	var b ir.Block
	var read []string
	switch typ := StrField(p, "type"); typ {
	case "input_text", "output_text", "text":
		b, read = textOf(p.Get("text"), assistant, phase), []string{"text"}
	case "refusal":
		b, read = textOf(p.Get("refusal"), assistant, phase), []string{"refusal"}
	case "input_image":
		m, ok := mediaOf(StrField(p, "image_url"), StrField(p, "file_id"))
		if !ok {
			return opaquePart(p)
		}
		b, read = ir.Block{Kind: ir.KindImage, Media: m}, []string{"image_url", "file_id"}
	case "input_file":
		m, ok := mediaOf(firstNonEmpty(StrField(p, "file_data"), StrField(p, "file_url")), StrField(p, "file_id"))
		if !ok {
			return opaquePart(p)
		}
		b, read = ir.Block{Kind: ir.KindDocument, Media: m}, []string{"file_data", "file_url", "file_id"}
	default:
		return opaquePart(p)
	}
	var e extb
	for j := range p.Len() {
		if k := p.Key(j); k != "type" && !contains(read, k) {
			e.put(partKnown[k], k, p.Index(j))
		}
	}
	b.Ext = e.ext()
	return b
}

func opaquePart(p *jsonv.Node) ir.Block { return opaqueOf(p, "part") }

// opaqueOf 把整个对象原样放进 Ext[responses].Known，Shape["opaque"] 记它是输入项（item）还是内容部分（part），
// 上游格式包写回时用。
func opaqueOf(n *jsonv.Node, what string) ir.Block {
	var e extb
	for j := range n.Len() {
		e.put(true, n.Key(j), n.Index(j))
	}
	e.d.Shape = map[string]string{"opaque": what}
	return ir.Block{Kind: ir.KindOpaque, Ext: e.ext()}
}

// mediaOf 读图片、文件的来源：data URL（data:<类型>;base64,<数据>）、网址、file_id。都没有时 ok=false。
func mediaOf(url, fileID string) (*ir.Media, bool) {
	switch {
	case strings.HasPrefix(url, "data:"):
		mt, data, ok := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,")
		if !ok {
			return nil, false
		}
		return &ir.Media{MediaType: mt, Data: ir.S(data)}, true
	case url != "":
		return &ir.Media{URL: url}, true
	case fileID != "":
		return &ir.Media{FileID: fileID}, true
	}
	return nil, false
}

// argsJSON 把 function_call.arguments（参数 JSON 写成的字符串）变成参数 JSON。空的、不是合法 JSON 的写 {}（照 sub2api，
// 中间格式要求参数是合法 JSON）。
func argsJSON(v *jsonv.Node) json.RawMessage {
	if v == nil {
		return json.RawMessage("{}")
	}
	if v.Kind() == jsonv.KindObject {
		return RawOf(v)
	}
	s := strings.TrimSpace(v.Str())
	if s == "" || !json.Valid([]byte(s)) {
		return json.RawMessage("{}")
	}
	return json.RawMessage(s)
}

// outputBlocks 读 function_call_output.output：字符串，或内容部分的数组。
func outputBlocks(v *jsonv.Node, i int) ([]ir.Block, error) {
	if v == nil || v.Kind() == jsonv.KindNull {
		return nil, nil
	}
	if v.Kind() == jsonv.KindString {
		if ir.StrOf(v).IsEmpty() {
			return nil, nil
		}
		return []ir.Block{{Kind: ir.KindText, Text: ir.StrOf(v)}}, nil
	}
	bs, err := contentBlocks(v, i, false, "")
	if err != nil {
		return nil, fmt.Errorf("input[%d].output 应该是字符串或数组", i)
	}
	return bs, nil
}

// ---- reasoning 输入项和签名 ----

// sigOnly 记下一个“只有签名”的思考块：拆开的 rs1. 包里带 dir（docs/host.md 第八节）。
type sigOnly struct {
	msg, block int // 在 r.Messages 里的位置
	dir, kind  string
	raw        json.RawMessage // 原签名，挂不上时退回 Ext[responses]
}

// reasoningItem 读 reasoning 项：摘要连成思考文字；encrypted_content 是 rs1. 包就拆开（别家的签名，
// 例如 Antigravity 的 thoughtSignature），否则是 Codex 自己的密文，和 id 一起进 Ext[responses].Known。
func (d *reqDecoder) reasoningItem(n *jsonv.Node, i int) error {
	d.started = true
	b := ir.Block{Kind: ir.KindThinking, Text: summaryText(n.Get("summary"))}
	enc := n.Get("encrypted_content")
	var so *sigOnly
	if enc != nil && enc.Kind() == jsonv.KindString && enc.Str() != "" {
		fm, p, err := ir.UnpackSig(enc.Str())
		switch {
		case errors.Is(err, ir.ErrNotPacked) || fm == llm.FormatResponses:
			known := map[string]json.RawMessage{"encrypted_content": RawOf(enc)}
			if id := n.Get("id"); id != nil && id.Kind() == jsonv.KindString {
				known["id"] = RawOf(id)
			}
			b.Ext = ir.Ext{llm.FormatResponses: {Known: known}}
		case err != nil:
			return fmt.Errorf("input[%d].encrypted_content：签名坏了（%v）", i, err)
		default:
			b.Ext = ir.Ext{fm: {Known: p.Ext, Model: p.Model}}
			if p.Dir != "" {
				so = &sigOnly{dir: p.Dir, kind: p.Kind, raw: RawOf(enc)}
			}
		}
	}
	if ext := d.leftover(n, "summary", "encrypted_content"); ext != nil {
		b.Ext = mergeExt(b.Ext, ext)
	}
	d.add(ir.RoleAssistant, b)
	if so != nil {
		so.msg = len(d.r.Messages) - 1
		so.block = len(d.r.Messages[so.msg].Blocks) - 1
		d.sigs = append(d.sigs, *so)
	}
	return nil
}

// summaryText 把 summary 数组里的 summary_text 用空行连起来。只有一段时引用原文。
func summaryText(v *jsonv.Node) ir.Str {
	if v == nil || v.Kind() != jsonv.KindArray {
		return ir.Str{}
	}
	var texts []*jsonv.Node
	for i := range v.Len() {
		if t := v.Index(i).Get("text"); t != nil && t.Kind() == jsonv.KindString && t.Str() != "" {
			texts = append(texts, t)
		}
	}
	switch len(texts) {
	case 0:
		return ir.Str{}
	case 1:
		return ir.StrOf(texts[0])
	}
	parts := make([]string, len(texts))
	for i, t := range texts {
		parts[i] = t.Str()
	}
	return ir.S(strings.Join(parts, "\n\n"))
}

// attachSigOnly 把只有签名的思考块挂到它指的相邻块上（同 codec/claude attachSigOnly）。
// 方向或种类对不上的，签名退回 Ext[responses].Known["encrypted_content"]，当普通思考块留着。
func (d *reqDecoder) attachSigOnly() {
	if len(d.sigs) == 0 {
		return
	}
	drop := map[[2]int]bool{}
	for _, s := range d.sigs {
		bs := d.r.Messages[s.msg].Blocks
		t := s.block - 1
		if s.dir == "next" {
			t = s.block + 1
		}
		self := &bs[s.block]
		if (s.dir != "prev" && s.dir != "next") || t < 0 || t >= len(bs) || drop[[2]int{s.msg, t}] || string(bs[t].Kind) != s.kind {
			self.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"encrypted_content": s.raw}}}
			continue
		}
		bs[t].Ext = mergeExt(bs[t].Ext, self.Ext)
		drop[[2]int{s.msg, s.block}] = true
	}
	for mi := range d.r.Messages {
		m := &d.r.Messages[mi]
		out := m.Blocks[:0]
		for bi, b := range m.Blocks {
			if !drop[[2]int{mi, bi}] {
				out = append(out, b)
			}
		}
		m.Blocks = out
	}
}

// mergeExt 合并两份附加信息，b 的同名字段覆盖 a 的。
func mergeExt(a, b ir.Ext) ir.Ext {
	if len(a) == 0 {
		return b
	}
	for f, x := range b {
		y := a[f]
		y.Known = mergeMap(y.Known, x.Known)
		y.Unknown = mergeMap(y.Unknown, x.Unknown)
		y.Shape = mergeMap(y.Shape, x.Shape)
		if x.Model != "" {
			y.Model = x.Model
		}
		a[f] = y
	}
	return a
}

func mergeMap[V any](a, b map[string]V) map[string]V {
	if len(b) == 0 {
		return a
	}
	if a == nil {
		a = make(map[string]V, len(b))
	}
	for k, v := range b {
		a[k] = v
	}
	return a
}

// ---- tools、tool_choice、reasoning、text ----

func (d *reqDecoder) tools(v *jsonv.Node) error {
	if v.Kind() == jsonv.KindNull {
		return nil
	}
	if v.Kind() != jsonv.KindArray {
		return errors.New("请求.tools 应该是数组")
	}
	for i := range v.Len() {
		t := v.Index(i)
		if t.Kind() != jsonv.KindObject {
			return fmt.Errorf("tools[%d] 应该是 JSON 对象", i)
		}
		d.r.Tools = append(d.r.Tools, toolOf(t))
	}
	return nil
}

// toolOf 读一个工具。function 进中间格式；web_search、web_search_preview 是网页搜索；别的整个放进 Ext[responses].Known。
func toolOf(t *jsonv.Node) ir.Tool {
	var e extb
	switch typ := StrField(t, "type"); typ {
	case "function":
		out := ir.Tool{Kind: ir.ToolFunction, Name: StrField(t, "name")}
		if s := t.Get("description"); s != nil && s.Kind() == jsonv.KindString {
			out.Description = ir.StrOf(s)
		}
		if p := t.Get("parameters"); p != nil && p.Kind() == jsonv.KindObject {
			out.Schema = RawOf(p)
		}
		for j := range t.Len() {
			if k := t.Key(j); k != "type" && k != "name" && k != "description" && k != "parameters" {
				e.put(k == "strict", k, t.Index(j))
			}
		}
		out.Ext = e.ext()
		return out
	case "web_search", "web_search_preview":
		for j := range t.Len() {
			e.put(true, t.Key(j), t.Index(j))
		}
		return ir.Tool{Kind: ir.ToolWebSearch, Name: "web_search", Ext: e.ext()}
	default:
		for j := range t.Len() {
			e.put(true, t.Key(j), t.Index(j))
		}
		return ir.Tool{Kind: ir.ToolOpaque, Name: firstNonEmpty(StrField(t, "name"), typ), Ext: e.ext()}
	}
}

// toolChoice："auto"、"required"、"none"、{"type":"function","name":X}；别的写法原样进 Ext[responses].Known。
func (d *reqDecoder) toolChoice(v *jsonv.Node) {
	switch {
	case v.Kind() == jsonv.KindString && (v.Str() == "auto" || v.Str() == "none"):
		d.r.ToolChoice.Mode = v.Str()
	case v.Kind() == jsonv.KindString && v.Str() == "required":
		d.r.ToolChoice.Mode = "any"
	case v.Kind() == jsonv.KindObject && StrField(v, "type") == "function" && StrField(v, "name") != "":
		d.r.ToolChoice = ir.ToolChoice{Mode: "tool", Name: StrField(v, "name")}
	case v.Kind() != jsonv.KindNull:
		d.topExt.put(true, "tool_choice", v)
	}
}

// reasoning：effort none 是关思考，别的档位是 adaptive 加档位；summary 等别的字段进 Ext[responses].Known（reasoning.summary）。
func (d *reqDecoder) reasoning(v *jsonv.Node) error {
	if v.Kind() == jsonv.KindNull {
		return nil
	}
	if v.Kind() != jsonv.KindObject {
		return errors.New("请求.reasoning 应该是 JSON 对象")
	}
	for i := range v.Len() {
		k, x := v.Key(i), v.Index(i)
		switch {
		case k == "effort" && x.Kind() == jsonv.KindString && x.Str() == "none":
			d.r.Thinking = ir.Thinking{Mode: ir.ThinkOff}
		case k == "effort" && x.Kind() == jsonv.KindString && x.Str() != "":
			d.r.Thinking = ir.Thinking{Mode: ir.ThinkAdaptive, Effort: ir.Effort(x.Str())}
		case k == "effort" && x.Kind() == jsonv.KindNull:
		default:
			d.topExt.put(true, "reasoning."+k, x)
		}
	}
	return nil
}

// text：format 是 json_schema 时进 OutputFormat（整个对象，上游格式包读 schema、name、strict）；别的字段进 Ext[responses].Known。
func (d *reqDecoder) text(v *jsonv.Node) error {
	if v.Kind() == jsonv.KindNull {
		return nil
	}
	if v.Kind() != jsonv.KindObject {
		return errors.New("请求.text 应该是 JSON 对象")
	}
	for i := range v.Len() {
		k, x := v.Key(i), v.Index(i)
		if k == "format" && x.Kind() == jsonv.KindObject && StrField(x, "type") == "json_schema" {
			d.r.OutputFormat = RawOf(x)
			continue
		}
		d.topExt.put(true, "text."+k, x)
	}
	return nil
}

func intOf(v *jsonv.Node, k string) (int, error) {
	if v.Kind() == jsonv.KindNull {
		return 0, nil
	}
	var n int
	if v.Kind() != jsonv.KindNumber || json.Unmarshal([]byte(v.Num()), &n) != nil {
		return 0, fmt.Errorf("请求.%s 应该是整数", k)
	}
	return n, nil
}

func floatOf(v *jsonv.Node, k string) (*float64, error) {
	if v.Kind() == jsonv.KindNull {
		return nil, nil
	}
	var f float64
	if v.Kind() != jsonv.KindNumber || json.Unmarshal([]byte(v.Num()), &f) != nil {
		return nil, fmt.Errorf("请求.%s 应该是数字", k)
	}
	return &f, nil
}

// ---- Ext[responses] ----

// extb 攒一个对象的 Ext[responses]。
type extb struct{ d ir.ExtData }

// put 放一个字段：known 为真进 Known，否则进 Unknown。值切原文字节。
func (e *extb) put(known bool, k string, v *jsonv.Node) {
	m := &e.d.Unknown
	if known {
		m = &e.d.Known
	}
	if *m == nil {
		*m = map[string]json.RawMessage{}
	}
	(*m)[k] = RawOf(v)
}

// ext 返回攒好的附加信息；什么都没有时返回 nil。
func (e *extb) ext() ir.Ext {
	if e.d.Known == nil && e.d.Unknown == nil && e.d.Shape == nil {
		return nil
	}
	return ir.Ext{llm.FormatResponses: e.d}
}
