package responses

import (
	"crypto/sha256"
	"encoding/hex"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
)

// EncodeRequest 见 conv.go。只改 r.ToolNames。
//
// 请求体的键按固定顺序写：model、instructions、input、tools、tool_choice、parallel_tool_calls、
// reasoning、store、stream、include、prompt_cache_key、text，最后是 Ext[responses] 里的字段。
//
// 请求体直接拼字节（docs/host.md 17.5）：引用原文的文字、工具 schema 直接复制原始字节，不解码再转义。
// 丢弃清单的顺序：系统提示、对话、工具、思考参数、没发的采样参数、顶层附加信息。
func (c Codec) encodeRequest(r *ir.Request) ([]byte, ir.Dropped, error) {
	e := &Encoder{Req: r}
	for _, t := range r.Tools {
		switch t.Kind {
		case ir.ToolWebSearch:
			return nil, nil, ErrWebSearch
		case ir.ToolFunction:
			e.hasTools = true
		case ir.ToolOpaque:
			e.hasTools = e.hasTools || OwnOpaque(t.Ext)
		}
	}
	e.Names, r.ToolNames = toolname.ShortToolNames(r, MaxToolName)
	e.hasReasoning = !(r.Thinking.Mode == ir.ThinkBudget && r.Thinking.Budget == -1)
	e.ext = e.buildExt()
	e.B = make([]byte, 0, SizeHint(r))

	e.B = append(e.B, `{"model":`...)
	e.B = jsonw.AppendQuoted(e.B, r.Model)
	e.B = AppendKey(e.B, false, "instructions")
	e.instructions()
	e.beginInput()
	e.messages()
	e.endInput()
	e.tools()
	e.reasoning()
	e.B = append(e.B, `,"store":false,"stream":true,"include":["reasoning.encrypted_content"]`...)
	if r.UpstreamSession != "" {
		e.B = AppendStr(e.B, "prompt_cache_key", r.UpstreamSession)
	}
	e.outputFormat()
	e.DropUnsent()
	e.B = appendExtras(e.B, e.ext, false)
	e.B = append(e.B, '}')
	e.DropExt(Loc{}, r.Ext)
	return e.B, e.Drops, nil
}

// encoder 是一次 EncodeRequest 的状态。
type Encoder struct {
	Req   *ir.Request
	Names map[string]string // 原名 → 短名；没有超长的名字时为 nil
	B     []byte            // 请求体
	Drops ir.Dropped

	nItems       int     // input 里已经写的项数
	hasTools     bool    // 有函数工具（会写 tools、tool_choice）
	hasReasoning bool    // 会写 reasoning
	ext          *extObj // 要放回的 Ext[responses]；没有时为 nil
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

// instructions 写 instructions：各段系统提示用空行连起来。不是文字的系统块进丢弃清单。
func (e *Encoder) instructions() {
	e.B = append(e.B, '"')
	first := true
	for i, b := range e.Req.System {
		if !e.SystemText(i, b) {
			continue
		}
		if !first {
			e.B = append(e.B, `\n\n`...)
		}
		first = false
		e.B = b.Text.AppendInner(e.B)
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

// reasoning 写 reasoning.effort，换算表见 effort.go。
func (e *Encoder) reasoning() {
	eff, ok := e.Effort()
	if !ok {
		return
	}
	e.B = append(e.B, `,"reasoning":{"effort":`...)
	e.B = jsonw.AppendQuoted(e.B, eff)
	e.B = appendExtras(e.B, e.ext.sub("reasoning"), false)
	e.B = append(e.B, '}')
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

// dropUnsent 记下中间格式里有、但 responses 请求体不写的采样参数。
// sub2api 发 Codex 订阅号前删掉 max_output_tokens、temperature、top_p、stop_sequences
// （openai_codex_transform.go 的 openAICodexOAuthUnsupportedFields），推断后端不收。
func (e *Encoder) DropUnsent() {
	const why = "Codex 订阅后端不收这个参数（照 sub2api）"
	if e.Req.MaxTokens > 0 {
		e.DropRoutine("max_tokens", "delete", "max_tokens", why)
	}
	if e.Req.Sampling.Temperature != nil {
		e.DropRoutine("sampling.temperature", "delete", "temperature", why)
	}
	if e.Req.Sampling.TopP != nil {
		e.DropRoutine("sampling.top_p", "delete", "top_p", why)
	}
	if len(e.Req.Sampling.Stop) > 0 {
		e.DropRoutine("sampling.stop", "delete", "stop", why)
	}
}

func sha8(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:8])
}
