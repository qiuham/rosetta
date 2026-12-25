package claude

import (
	"strconv"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// exempt 是“按设计不带”的别家字段（设计稿 9.8）：生成 claude 请求时不写，也不进丢弃清单。
// responses 的这几个是 Responses 客户端（pi、Codex 命令行）每次都带、claude 格式没有对应的记账字段：
// 推理摘要的写法、回答的详略、输出文字的标注和概率、工具 schema 的严格模式。
var exempt = map[llm.Format]map[string]bool{
	llm.FormatResponses: set("prompt_cache_key", "store", "include", "stream", "id", "status",
		"reasoning.summary", "text.verbosity", "annotations", "logprobs", "strict"),
}

// encodeRequest 从中间格式生成 claude 请求体（以前 codec/claude 的 EncodeRequest）。
// 写法照 Ext[claude].Shape；Ext[claude] 的 Known、Unknown 写回，同名时以中间格式为准（write.go 的 merge）。
// 别家的附加信息不写，除了 exempt 表里的都进丢弃清单。
//
// 请求体直接拼字节（docs/host.md 17.5）：引用原文的文字照搬原始字节，工具 schema、工具参数、附加信息的值照搬原文。
// 键的顺序：model、messages、system、tools、tool_choice、thinking、output_config、max_tokens、temperature、top_p、
// stop_sequences、stream，最后是 Ext[claude] 里的字段。
// 丢弃清单的顺序：对话、系统提示、工具、思考参数、顶层附加信息。
func encodeRequest(r *ir.Request, maxTokens int) ([]byte, ir.Dropped, error) {
	view := normalizeForClaude(r)
	e := &reqWriter{b: make([]byte, 0, sizeHint(r)), maxTokens: maxTokens, drops: view.drops}
	x := e.objExt(r.Ext)
	o := newObj()
	e.b = append(e.b, '{')
	e.str(&o, "model", r.Model)
	e.key(&o, "messages")
	e.b = append(e.b, '[')
	for i := range view.messages {
		if i > 0 {
			e.b = append(e.b, ',')
		}
		m := &view.messages[i]
		e.message(m, wpath{top: atMessages, i: m.origMsg})
	}
	e.b = append(e.b, ']')
	sh := r.Ext[llm.FormatClaude].Shape
	if len(view.system) > 0 || sh["system"] != "" {
		e.key(&o, "system")
		e.content(view.system, sh["system"], wpath{top: atSystem, i: -1}, view.systemSrc)
	}
	nTools := e.tools(&o, r.Tools)
	e.params(r, &o, x.ents, nTools > 0)
	e.end(&o, x, wpath{i: -1})
	return e.b, e.drops, nil
}

// reqWriter 是一次 EncodeRequest 的状态。
type reqWriter struct {
	b         []byte // 请求体
	drops     ir.Dropped
	maxTokens int // 中间格式没有 max_tokens 时写的值（选项 default_max_tokens）
}

// wpath 是丢弃清单里的路径，例如 messages[3].blocks[0].tool_result.blocks[1]。
// 按值传，平时不分配；只在真要记一条丢弃时才拼成字符串（docs/host.md 17.5 第 6 条）。
type wpath struct {
	top  *at // messages、system、tools、thinking；nil 是顶层
	i    int // top 的下标；-1 是没有
	n    int // 块的层数：第 1 层是 .blocks[j]，往下每层是 .tool_result.blocks[j]
	j    [4]int
	deep string // 超过 4 层时，前面几层拼好的文字（只在很深的嵌套时分配）
}

// block 返回下面第 j 个块的路径。
func (p wpath) block(j int) wpath {
	if p.n == len(p.j) {
		p = wpath{i: -1, deep: p.String()}
	}
	p.j[p.n] = j
	p.n++
	return p
}

func (p wpath) String() string {
	s := p.deep
	if s == "" {
		s = p.top.String()
		if p.i >= 0 {
			s += "[" + strconv.Itoa(p.i) + "]"
		}
	}
	for k := range p.n {
		if k == 0 && p.deep == "" {
			s += ".blocks["
		} else {
			s += ".tool_result.blocks["
		}
		s += strconv.Itoa(p.j[k]) + "]"
	}
	return s
}

// drop 记一条丢弃。路径只在这时才拼成字符串。
func (e *reqWriter) drop(path wpath, action, what, reason string) {
	e.drops = append(e.drops, ir.Drop{Path: path.String(), Action: action, What: what, Reason: reason})
}

// sizeHint 估请求体的大小，一次分配够：大块内容的原文长度，加每块、每个工具 64 字节，加 1 KB。
func sizeHint(r *ir.Request) int {
	n := 1024 + len(r.OutputFormat)
	for _, b := range r.System {
		n += blockLen(b)
	}
	for _, t := range r.Tools {
		n += 128 + len(t.Name) + strLen(t.Description) + len(t.Schema)
	}
	for _, m := range r.Messages {
		n += 32
		for _, b := range m.Blocks {
			n += blockLen(b)
		}
	}
	return n
}

func blockLen(b ir.Block) int {
	n := 64 + strLen(b.Text)
	if b.Media != nil {
		n += 64 + len(b.Media.MediaType) + strLen(b.Media.Data) + len(b.Media.URL) + len(b.Media.FileID)
	}
	if b.ToolUse != nil {
		n += 64 + len(b.ToolUse.ID) + len(b.ToolUse.Name) + len(b.ToolUse.Input)
	}
	if b.ToolResult != nil {
		n += 64 + len(b.ToolResult.ToolUseID)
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

func (e *reqWriter) message(m *claudeMessage, path wpath) {
	x := e.objExt(m.msg.Ext)
	o := newObj()
	e.b = append(e.b, '{')
	e.str(&o, "role", string(m.msg.Role))
	e.key(&o, "content")
	e.content(m.msg.Blocks, m.msg.Ext[llm.FormatClaude].Shape["content"], path, m.src)
	e.end(&o, x, path)
}

// content 写内容：原文是字符串、并且现在只有一个没有附加信息的文字块时写回字符串，否则写块数组。
// 写不了的块不写，进丢弃清单。src 给了时（消息和顶层系统提示的块）路径用原始位置。
func (e *reqWriter) content(bs []ir.Block, sh string, path wpath, src []blockSrc) {
	if sh == "string" {
		if len(bs) == 0 {
			e.b = append(e.b, `""`...)
			return
		}
		if len(bs) == 1 && bs[0].Kind == ir.KindText && len(bs[0].Ext) == 0 && bs[0].Phase == "" {
			e.b = bs[0].Text.AppendJSON(e.b)
			return
		}
	}
	e.b = append(e.b, '[')
	first := true
	for i := range bs {
		bp := path.block(i)
		if src != nil {
			bp = src[i].path()
		}
		e.block(&bs[i], &first, bp)
	}
	e.b = append(e.b, ']')
}

// block 写一个块（数组里的一项，前面按需写逗号）。写不了的不写，并进丢弃清单。
func (e *reqWriter) block(b *ir.Block, first *bool, path wpath) {
	thinking := ""
	switch b.Kind {
	case ir.KindText, ir.KindImage, ir.KindDocument, ir.KindToolUse, ir.KindToolResult:
	case ir.KindThinking:
		if thinking = e.thinkingType(b, path); thinking == "" {
			return
		}
	default:
		if _, ok := b.Ext[llm.FormatClaude]; !ok {
			e.drop(path, "delete", "block."+string(b.Kind), "claude 格式表示不了别家的这种块")
			return
		}
	}
	sep(&e.b, first)
	x := e.objExt(b.Ext)
	o := newObj()
	e.b = append(e.b, '{')
	switch b.Kind {
	case ir.KindText:
		e.str(&o, "type", "text")
		e.text(&o, "text", b.Text)
		if b.Phase != "" {
			e.drop(path, "rewrite", "text.phase", "claude 格式没有 phase，写成普通文字")
		}
	case ir.KindThinking:
		e.str(&o, "type", thinking)
		if thinking == "thinking" {
			e.text(&o, "thinking", b.Text)
		}
	case ir.KindImage, ir.KindDocument:
		e.str(&o, "type", string(b.Kind))
		if b.Media != nil {
			e.key(&o, "source")
			e.media(b.Media, x.ents)
		}
	case ir.KindToolUse:
		e.toolUse(b.ToolUse, &o)
	case ir.KindToolResult:
		e.toolResult(b, &o, path)
	}
	e.end(&o, x, path)
}

// thinkingType 返回思考块写成哪种类型：thinking 或 redacted_thinking。
// 签名只来自别家（没有 Ext[claude] 的签名）时返回空串，整块不写：claude 认不出别家的签名。
func (e *reqWriter) thinkingType(b *ir.Block, path wpath) string {
	if reason := thinkingDropReason(b); reason != "" {
		e.drop(path, "delete", "thinking.signature", reason)
		return ""
	}
	cl := b.Ext[llm.FormatClaude]
	if cl.Shape["type"] == "redacted_thinking" {
		return "redacted_thinking"
	}
	if _, own := cl.Known["signature"]; !own {
		if _, data := cl.Known["data"]; data { // 从 Anthropic 流读来的 redacted_thinking（upstream.go）
			return "redacted_thinking"
		}
	}
	return "thinking"
}

// thinkingDropReason 说思考块的签名是不是只来自别家（claude 认不出），是的话返回丢弃原因。
func thinkingDropReason(b *ir.Block) string {
	cl := b.Ext[llm.FormatClaude]
	if cl.Shape["type"] == "redacted_thinking" {
		return ""
	}
	if _, own := cl.Known["signature"]; own {
		return ""
	}
	if _, data := cl.Known["data"]; data {
		return ""
	}
	for fm, d := range b.Ext {
		if fm != llm.FormatClaude && len(d.Known) > 0 {
			return "签名来自别家格式"
		}
	}
	return ""
}

// media 写图片、文档的 source 对象。块的附加信息里 source. 开头的条目补在这个对象里。
func (e *reqWriter) media(m *ir.Media, ents []extEntry) {
	o := newObj()
	e.b = append(e.b, '{')
	switch {
	case !m.Data.IsEmpty():
		e.str(&o, "type", "base64")
		e.str(&o, "media_type", m.MediaType)
		e.text(&o, "data", m.Data)
	case m.URL != "":
		e.str(&o, "type", "url")
		e.str(&o, "url", m.URL)
	default:
		e.str(&o, "type", "file")
		e.str(&o, "file_id", m.FileID)
	}
	if m.Data.IsEmpty() && m.MediaType != "" {
		e.str(&o, "media_type", m.MediaType)
	}
	e.close(&o, ents, "source.")
}

func (e *reqWriter) toolUse(u *ir.ToolUse, o *obj) {
	e.str(o, "type", "tool_use")
	if u == nil {
		return
	}
	e.str(o, "id", u.ID)
	e.str(o, "name", u.Name)
	e.key(o, "input")
	if len(u.Input) == 0 {
		e.b = append(e.b, "{}"...)
	} else {
		e.b = append(e.b, u.Input...)
	}
}

func (e *reqWriter) toolResult(b *ir.Block, o *obj, path wpath) {
	e.str(o, "type", "tool_result")
	t := b.ToolResult
	if t == nil {
		return
	}
	e.str(o, "tool_use_id", t.ToolUseID)
	sh := b.Ext[llm.FormatClaude].Shape
	if len(t.Content) > 0 || sh["content"] != "" {
		e.key(o, "content")
		e.content(t.Content, sh["content"], path, nil)
	}
	if t.IsError || sh["is_error"] == "false" {
		e.key(o, "is_error")
		e.b = strconv.AppendBool(e.b, t.IsError)
	}
}
