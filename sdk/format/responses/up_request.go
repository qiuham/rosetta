package responses

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
)

// EncodeRequest 见 conv.go。只改 r.ToolNames。
//
// 请求体的键按固定顺序写：model、instructions（有文字才写）、input、tools（含 tool_choice、
// parallel_tool_calls，客户端给了才写）、max_output_tokens、temperature、top_p、reasoning、
// store、stream、include、prompt_cache_key、text，最后是 Ext[responses] 里的字段。
//
// 请求体直接拼字节（docs/host.md 17.5）：引用原文的文字、工具 schema 直接复制原始字节，不解码再转义。
// 丢弃清单的顺序：系统提示、对话、工具、思考参数、采样参数、顶层附加信息。
func (c Codec) encodeRequest(r *ir.Request) ([]byte, ir.Dropped, error) {
	e := &Encoder{Req: r}
	for _, t := range r.Tools {
		if t.Kind == ir.ToolWebSearch && !nativeWebSearch(t) {
			return nil, nil, ErrWebSearch
		}
	}
	e.Names, r.ToolNames = toolname.ShortToolNames(r, MaxToolName)
	e.effort, e.hasReasoning = e.effortOf()
	e.setupInclude()
	if extHas(r, "previous_response_id") {
		e.Drop("previous_response_id", "delete", "previous_response_id", "网关无状态，不使用 previous_response_id")
	}
	e.B = make([]byte, 0, SizeHint(r))

	e.B = append(e.B, `{"model":`...)
	e.B = jsonw.AppendQuoted(e.B, r.Model)
	e.instructions()
	e.beginInput()
	e.messages()
	e.endInput()
	e.tools()
	e.params()
	e.ext = e.buildExt()
	e.reasoning()
	e.B = append(e.B, `,"store":false,"stream":true`...)
	e.writeInclude()
	if r.UpstreamSession != "" {
		e.B = AppendStr(e.B, "prompt_cache_key", r.UpstreamSession)
	}
	e.outputFormat()
	e.B = appendExtras(e.B, e.ext, false)
	e.B = append(e.B, '}')
	e.DropExt(Loc{}, r.Ext)
	return e.B, e.Drops, nil
}

// extHas 报告顶层 Ext[responses] 里有没有非 null 的字段 k（已知、不认识的都算）。
func extHas(r *ir.Request, k string) bool {
	v, ok := extValue(r, k)
	return ok && !bytes.Equal(bytes.TrimSpace(v), []byte("null"))
}

// encoder 是一次 EncodeRequest 的状态。
type Encoder struct {
	Req   *ir.Request
	Names map[string]string // 原名 → 短名；没有超长的名字时为 nil
	B     []byte            // 请求体
	Drops ir.Dropped

	nItems            int     // input 里已经写的项数
	effort            string  // 这次写的 reasoning.effort；hasReasoning 为假时不用
	hasReasoning      bool    // 会写 reasoning
	includeRaw        []byte  // 这次写的 include 数组原文
	hasInclude        bool    // 会写 include
	wroteInstructions bool    // 写了 instructions 键
	wroteToolChoice   bool    // 写了或明确丢弃了 tool_choice
	ext               *extObj // 要放回的 Ext[responses]；没有时为 nil
}

func (e *Encoder) Drop(path, action, what, reason string) {
	e.Drops = append(e.Drops, ir.Drop{Path: path, Action: action, What: what, Reason: reason})
}

// dropRoutine 记一条按设计每个请求都会有的丢弃（ir.Drop.Routine），日志只记 Debug。
func (e *Encoder) DropRoutine(path, action, what, reason string) {
	e.Drops = append(e.Drops, ir.Drop{Path: path, Action: action, What: what, Reason: reason, Routine: true})
}

// toolName 返回发给上游的工具名。
func (e *Encoder) ToolName(n string) string {
	if s, ok := e.Names[n]; ok {
		return s
	}
	return toolname.ShortToolName(n, MaxToolName)
}

// sizeHint 估请求体的大小，一次分配够：大块内容的原文长度，加每块、每个工具 64 字节，加 1 KB。
func SizeHint(r *ir.Request) int {
	n := 1024 + len(r.OutputFormat)
	for _, b := range r.System {
		n += 64 + strLen(b.Text)
	}
	for _, t := range r.Tools {
		n += 128 + len(t.Name) + strLen(t.Description) + len(t.Schema)
	}
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			n += blockLen(b)
		}
	}
	return n
}

func blockLen(b ir.Block) int {
	n := 64 + strLen(b.Text)
	if b.Media != nil {
		n += 64 + len(b.Media.MediaType) + strLen(b.Media.Data) + len(b.Media.URL)
	}
	if b.ToolUse != nil {
		n += 64 + len(b.ToolUse.Input) + len(b.ToolUse.Input)/8 // 参数写成字符串，引号要转义
	}
	if b.ToolResult != nil {
		for _, c := range b.ToolResult.Content {
			n += blockLen(c)
		}
	}
	return n
}

// strLen 是 Str 写成 JSON 大约的长度。不解码。
func strLen(s ir.Str) int {
	if s.IsEmpty() {
		return 2
	}
	n := s.Node()
	if raw := n.Raw(); raw != nil {
		return len(raw)
	}
	return len(n.Str()) + 2
}

// instructions 写 instructions：各段系统提示用空行连起来；没有文字时不写这个键。
// 不是文字的系统块仍进丢弃清单。
func (e *Encoder) instructions() {
	texts := make([]int, 0, len(e.Req.System))
	for i, b := range e.Req.System {
		if e.SystemText(i, b) {
			texts = append(texts, i)
		}
	}
	if len(texts) == 0 {
		return
	}
	e.wroteInstructions = true
	e.B = AppendKey(e.B, false, "instructions")
	e.B = append(e.B, '"')
	for n, i := range texts {
		if n > 0 {
			e.B = append(e.B, `\n\n`...)
		}
		e.B = e.Req.System[i].Text.AppendInner(e.B)
	}
	e.B = append(e.B, '"')
}

// systemText 记系统块的丢弃，返回这块要不要写。
func (e *Encoder) SystemText(i int, b ir.Block) bool {
	path := At("system", i)
	if b.Kind != ir.KindText {
		e.Drop(path.String(), "delete", "system."+string(b.Kind), "responses 格式的系统提示只收文字")
		return false
	}
	e.DropExt(path, b.Ext)
	return !b.Text.IsEmpty()
}

// reasoning 写 reasoning.effort，换算表见 up_effort.go。
func (e *Encoder) reasoning() {
	if !e.hasReasoning {
		return
	}
	e.B = append(e.B, `,"reasoning":{"effort":`...)
	e.B = jsonw.AppendQuoted(e.B, e.effort)
	e.B = appendExtras(e.B, e.ext.sub("reasoning"), false)
	e.B = append(e.B, '}')
}

// params 写 max_output_tokens、temperature、top_p；stop 标准 Responses 不支持，记丢弃不写。
func (e *Encoder) params() {
	switch n := e.Req.MaxTokens; {
	case n > 0:
		e.B = append(e.B, `,"max_output_tokens":`...)
		e.B = strconv.AppendInt(e.B, int64(n), 10)
	case n < 0:
		e.Drop("max_tokens", "delete", "max_tokens", "max_tokens 不能是负数，不写 max_output_tokens")
	}
	if t := e.Req.Sampling.Temperature; t != nil {
		e.B = append(e.B, `,"temperature":`...)
		e.B = strconv.AppendFloat(e.B, *t, 'g', -1, 64)
	}
	if t := e.Req.Sampling.TopP; t != nil {
		e.B = append(e.B, `,"top_p":`...)
		e.B = strconv.AppendFloat(e.B, *t, 'g', -1, 64)
	}
	stopIR := len(e.Req.Sampling.Stop) > 0
	raw, _ := extValue(e.Req, "stop")
	if stopIR || hasJSONValue(raw) {
		e.Drop("sampling.stop", "delete", "stop", "Responses 协议没有 stop 字段")
	}
}

// extValue 取顶层 Ext[responses] 的字段原值（已知、不认识的都算）。
func extValue(r *ir.Request, k string) (json.RawMessage, bool) {
	x := r.Ext[llm.FormatResponses]
	if v, ok := x.Known[k]; ok {
		return v, true
	}
	v, ok := x.Unknown[k]
	return v, ok
}

// hasJSONValue 报告字段有没有实际值：null、空串、空数组、空对象不算。
func hasJSONValue(raw json.RawMessage) bool {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		return false
	}
	switch t[0] {
	case '"':
		return len(t) > 2
	case '[', '{':
		if n, err := jsonv.Parse(t); err == nil {
			return n.Len() > 0
		}
	}
	return true
}

// setupInclude 定这次写的 include：客户端原值保留；写出了 reasoning 时并集加入
// reasoning.encrypted_content（客户端没有才加），不覆盖其它值、不重复。
func (e *Encoder) setupInclude() {
	raw := bytes.TrimSpace(e.Req.Ext[llm.FormatResponses].Known["include"])
	if !e.hasReasoning {
		if len(raw) > 0 {
			e.includeRaw, e.hasInclude = raw, true
		}
		return
	}
	var list []string
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &list); err != nil {
			e.Drop("include", "rewrite", "include", "原来的 include 不是字符串数组，只写 reasoning.encrypted_content")
			list = nil
		}
	}
	seen := make(map[string]bool, len(list)+1)
	clean := make([]string, 0, len(list)+1)
	for _, s := range list {
		if seen[s] {
			continue
		}
		seen[s] = true
		clean = append(clean, s)
	}
	if !seen["reasoning.encrypted_content"] {
		clean = append(clean, "reasoning.encrypted_content")
	}
	list = clean
	b := make([]byte, 0, 32+len(list)*32)
	b = append(b, '[')
	for i, s := range list {
		if i > 0 {
			b = append(b, ',')
		}
		b = jsonw.AppendQuoted(b, s)
	}
	b = append(b, ']')
	e.includeRaw, e.hasInclude = b, true
}

func (e *Encoder) writeInclude() {
	if !e.hasInclude {
		return
	}
	e.B = append(e.B, `,"include":`...)
	e.B = AppendCompact(e.B, e.includeRaw)
}

// outputFormat 把结构化输出的 schema 写成 text.format。
// OutputFormat 可以是 schema 本身，也可以是 {type: json_schema, schema, name, strict} 整个对象。
// 外层对象的 name、strict 不管 type 是什么都读（照改写前的 encoding/json 写法）。
func (e *Encoder) outputFormat() {
	of := e.Req.OutputFormat
	if len(of) == 0 {
		return
	}
	schema, name, strict := OutputSchemaNamed(of, "structured_output")
	e.B = append(e.B, `,"text":{"format":{"type":"json_schema"`...)
	e.B = AppendStr(e.B, "name", name)
	e.B = AppendKey(e.B, false, "strict")
	e.B = AppendBool(e.B, strict)
	e.B = AppendKey(e.B, false, "schema")
	e.B = AppendCompact(e.B, schema)
	f := e.ext.sub("text")
	e.B = appendExtras(e.B, f.sub("format"), false)
	e.B = append(e.B, '}')
	e.B = appendExtras(e.B, f, false)
	e.B = append(e.B, '}')
}

// outputSchemaNamed 读结构化输出：OutputFormat 可以是 schema 本身，也可以是 {type: json_schema, schema, name, strict} 整个对象。
// 外层对象的 name、strict 不管 type 是什么都读（照改写前的 encoding/json 写法）。没给名字时用 name。
func OutputSchemaNamed(of []byte, name string) (schema []byte, outName string, strict bool) {
	schema, outName = of, name
	if w, err := jsonv.Parse(of); err == nil && w.Kind() == jsonv.KindObject {
		if s := w.Get("schema"); s != nil && StrField(w, "type") == "json_schema" {
			schema = RawOf(s)
		}
		if n := StrField(w, "name"); n != "" {
			outName = n
		}
		if s := w.Get("strict"); s != nil && s.Kind() == jsonv.KindBool {
			strict = s.Bool()
		}
	}
	return schema, outName, strict
}

func sha8(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
