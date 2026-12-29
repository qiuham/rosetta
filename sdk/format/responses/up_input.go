package responses

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"rosetta/sdk/format/openai"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// input 的几种项，键顺序和改写前（encoding/json 按结构体字段）一样：
//
//	message：              {"type","role","phase"（可省）,"content":[部分…]}
//	input_text 等文字部分：{"type","text"}
//	input_image：          {"type","image_url" 或 "file_id"}
//	input_file：           {"type","file_data"、"file_url"、"file_id"、"filename"（有的才写）}
//	reasoning：            {"type","summary":[…],"encrypted_content"}
//	function_call：        {"type","call_id","name","arguments"}
//	function_call_output： {"type","call_id","output"}（字符串，或内容部分的数组）

// msgState 是正在写的一条消息：连续的文字、图片、文件块进同一条消息。
// 第一个部分到了才写消息头（open），flush 时写结尾。
type msgState struct {
	role   string
	phase  string
	open   bool
	nParts int
}

func (e *Encoder) beginInput() { e.B = AppendKey(e.B, false, "input") }

// endInput 结束 input 数组。一项都没有时写 null（和改写前一样）。
func (e *Encoder) endInput() {
	if e.nItems == 0 {
		e.B = append(e.B, "null"...)
		return
	}
	e.B = append(e.B, ']')
}

// item 开始写 input 的一项（写逗号或开头的方括号）。
func (e *Encoder) item() {
	if e.nItems == 0 {
		e.B = append(e.B, '[')
	} else {
		e.B = append(e.B, ',')
	}
	e.nItems++
}

// part 开始写消息的一个内容部分：消息还没开就先写消息头。
func (e *Encoder) part(cur *msgState) {
	if !cur.open {
		e.item()
		e.B = append(e.B, `{"type":"message"`...)
		e.B = AppendStr(e.B, "role", cur.role)
		if cur.phase != "" {
			e.B = AppendStr(e.B, "phase", cur.phase)
		}
		e.B = append(e.B, `,"content":[`...)
		cur.open, cur.nParts = true, 0
	}
	if cur.nParts > 0 {
		e.B = append(e.B, ',')
	}
	cur.nParts++
}

// flush 结束正在写的消息。
func (e *Encoder) flush(cur *msgState) {
	if !cur.open {
		return
	}
	e.B = append(e.B, "]}"...)
	cur.open = false
	cur.phase = ""
}

// textPart 写一个文字部分。
func (e *Encoder) textPart(cur *msgState, typ string, s ir.Str) {
	e.part(cur)
	e.B = AppendTextPart(e.B, typ, s)
}

func AppendTextPart(dst []byte, typ string, s ir.Str) []byte {
	dst = append(dst, `{"type":"`...)
	dst = append(dst, typ...)
	dst = append(dst, `","text":`...)
	dst = s.AppendJSON(dst)
	return append(dst, '}')
}

// messages 把对话写成 input 项。
//   - 文字、图片、文件块拼成 message 项；assistant 的 commentary 文字单独一条，带 phase。
//   - thinking 块还原成 reasoning 项，tool_use 写成 function_call，tool_result 写成 function_call_output。
//   - 中途的 system 消息改成 user 消息（照 CPA），进丢弃清单（rewrite）。
func (e *Encoder) messages() {
	pairing := ir.PairTools(e.Req.Messages)
	callDrops := make(map[ir.ToolPos]ir.ToolCallDrop, len(pairing.DropCalls))
	for _, d := range pairing.DropCalls {
		callDrops[d.Pos] = d
	}
	resultDrops := make(map[ir.ToolPos]ir.ToolResultDrop, len(pairing.DropResults))
	for _, d := range pairing.DropResults {
		resultDrops[d.Pos] = d
	}
	for mi, m := range e.Req.Messages {
		mpath := At("messages", mi)
		role := string(m.Role)
		if m.Role == ir.RoleSystem {
			role = string(ir.RoleUser)
			e.DropRoutine(mpath.Sub("role"), "rewrite", "message.role.system", "responses 格式对话中途的系统消息改成 user 消息")
		}
		cur := msgState{role: role}
		for bi, b := range m.Blocks {
			pos := ir.ToolPos{Msg: mi, Block: bi}
			if b.Kind == ir.KindToolUse {
				if _, ok := pairing.ByCall[pos]; !ok {
					what, reason := "tool_use", "tool_use 只能出现在 assistant 消息里"
					if d, ok := callDrops[pos]; ok {
						what, reason = openai.ToolCallProblemText(d.Problem)
					}
					e.Drop(mpath.Block(bi).String(), "delete", what, reason)
					continue
				}
			}
			if b.Kind == ir.KindToolResult {
				if _, ok := pairing.ByResult[pos]; !ok {
					what, reason := "tool_result", "tool_result 只能出现在 user 消息里"
					if d, ok := resultDrops[pos]; ok {
						what, reason = openai.ToolResultProblemText(d.Problem)
					}
					e.Drop(mpath.Block(bi).String(), "delete", what, reason)
					continue
				}
			}
			e.block(&cur, mpath.Block(bi), m.Role, b)
		}
		e.flush(&cur)
		e.DropExt(mpath, m.Ext)
	}
}

func (e *Encoder) block(cur *msgState, path Loc, role ir.Role, b ir.Block) {
	e.DropExt(path, b.Ext)
	switch b.Kind {
	case ir.KindText:
		e.text(cur, b)
	case ir.KindImage, ir.KindDocument:
		e.media(cur, path, b)
	case ir.KindThinking:
		e.flush(cur)
		e.thinking(path, role, b)
	case ir.KindToolUse:
		e.flush(cur)
		e.toolUse(path, b)
	case ir.KindToolResult:
		e.flush(cur)
		e.toolResult(path, b)
	case ir.KindOpaque:
		e.opaque(cur, path, b)
	default:
		e.Drop(path.String(), "delete", "block."+string(b.Kind), "responses 格式表示不了这种块")
	}
}

func (e *Encoder) text(cur *msgState, b ir.Block) {
	typ := "input_text"
	if cur.role == string(ir.RoleAssistant) {
		typ = "output_text"
		phase := b.Phase
		if phase == "" && b.Ext != nil {
			phase = KnownString(b.Ext[e.Format()].Known, "phase") // 客户端带回的签名里还原的
		}
		if phase != cur.phase {
			e.flush(cur)
			cur.phase = phase
		}
	}
	e.textPart(cur, typ, b.Text)
}

func (e *Encoder) media(cur *msgState, path Loc, b ir.Block) {
	if cur.role == string(ir.RoleAssistant) {
		e.Drop(path.String(), "delete", "block."+string(b.Kind), "responses 格式的 assistant 消息不能带图片和文件")
		return
	}
	p, ok := MediaPlan(b)
	if !ok {
		e.Drop(path.String(), "delete", "block."+string(b.Kind), "responses 格式放不下这种来源的图片或文件")
		return
	}
	if cur.phase != "" {
		e.flush(cur)
	}
	e.part(cur)
	e.B = p.Append(e.B, b.Media)
}

// opaque 写回本格式自己的 opaque 块（DecodeRequest 读进来的，整项或整个内容部分在 Ext[responses].Known）：
// Shape["opaque"] 是 item 时写成一个输入项，是 part 时写成当前消息的一个内容部分。别家的 opaque 块进丢弃清单。
func (e *Encoder) opaque(cur *msgState, path Loc, b ir.Block) {
	x := b.Ext[e.Format()]
	switch {
	case !OwnOpaque(b.Ext):
		e.Drop(path.String(), "delete", "block.opaque", "responses 格式表示不了这种块")
	case x.Shape["opaque"] == "part":
		e.part(cur)
		e.B = AppendOpaque(e.B, x.Known)
	default:
		e.flush(cur)
		e.item()
		e.B = AppendOpaque(e.B, x.Known)
	}
}

// ownOpaque 报告附加信息里有没有本格式原样保管的整个对象（DecodeRequest 读的 opaque 块、opaque 工具）。
func OwnOpaque(x ir.Ext) bool { return len(x[llm.FormatResponses].Known) > 0 }

// appendOpaque 把原样保管的对象写回：type 写在最前，别的键按名字排。
func AppendOpaque(dst []byte, known map[string]json.RawMessage) []byte {
	dst = append(dst, '{')
	first := true
	if t, ok := known["type"]; ok {
		dst = AppendKey(dst, true, "type")
		dst = AppendCompact(dst, t)
		first = false
	}
	for _, k := range SortedKeys(known) {
		if k == "type" {
			continue
		}
		dst = appendKeyQuoted(dst, first, k)
		first = false
		dst = AppendCompact(dst, known[k])
	}
	return append(dst, '}')
}

// mediaKind 是图片、文件写成哪种内容部分。
type mediaKind uint8

const (
	imageData mediaKind = iota + 1 // input_image，image_url 是 data URL
	imageURL                       // input_image，image_url
	imageFile                      // input_image，file_id
	docText                        // input_text，text/* 文件解开的文字
	docPDF                         // input_file，file_data 是 data URL
	docURL                         // input_file，file_url
	docFile                        // input_file，file_id
)

// mediaOut 是 mediaPlan 定下的写法。docText 时 text 是解开的文字。
type MediaOut struct {
	kind mediaKind
	text string
}

// mediaPlan 定图片、文件的写法，不写字节（放不下时调用方要记丢弃）。照 CPA claudeImageInputPart、
// claudeDocumentInputFile：图片 base64 写成 data URL；PDF 写成 input_file；纯文字文件（text/*）解开写成 input_text。
func MediaPlan(b ir.Block) (MediaOut, bool) {
	m := b.Media
	if m == nil {
		return MediaOut{}, false
	}
	if b.Kind == ir.KindImage {
		switch {
		case !m.Data.IsEmpty():
			return MediaOut{kind: imageData}, true
		case m.URL != "":
			return MediaOut{kind: imageURL}, true
		case m.FileID != "":
			return MediaOut{kind: imageFile}, true
		}
		return MediaOut{}, false
	}
	switch {
	case !m.Data.IsEmpty() && strings.HasPrefix(m.MediaType, "text/"):
		raw, err := base64.StdEncoding.DecodeString(m.Data.String())
		if err != nil || !utf8.Valid(raw) {
			return MediaOut{}, false
		}
		return MediaOut{kind: docText, text: string(raw)}, true
	case !m.Data.IsEmpty() && strings.EqualFold(m.MediaType, "application/pdf"):
		return MediaOut{kind: docPDF}, true
	case m.URL != "":
		return MediaOut{kind: docURL}, true
	case m.FileID != "":
		return MediaOut{kind: docFile}, true
	}
	return MediaOut{}, false
}

// append 按 mediaPlan 定下的写法写内容部分。
func (p MediaOut) Append(dst []byte, m *ir.Media) []byte {
	switch p.kind {
	case imageData:
		mt := m.MediaType
		if mt == "" {
			mt = "application/octet-stream"
		}
		dst = append(dst, `{"type":"input_image","image_url":`...)
		dst = appendDataURL(dst, mt, m.Data)
	case imageURL:
		dst = append(dst, `{"type":"input_image"`...)
		dst = AppendStr(dst, "image_url", m.URL)
	case imageFile:
		dst = append(dst, `{"type":"input_image"`...)
		dst = AppendStr(dst, "file_id", m.FileID)
	case docText:
		dst = append(dst, `{"type":"input_text","text":`...)
		dst = jsonw.AppendQuoted(dst, p.text)
	case docPDF:
		dst = append(dst, `{"type":"input_file","file_data":`...)
		dst = appendDataURL(dst, m.MediaType, m.Data)
		dst = AppendStr(dst, "filename", "document.pdf")
	case docURL:
		dst = append(dst, `{"type":"input_file"`...)
		dst = AppendStr(dst, "file_url", m.URL)
	case docFile:
		dst = append(dst, `{"type":"input_file"`...)
		dst = AppendStr(dst, "file_id", m.FileID)
	}
	return append(dst, '}')
}

// appendDataURL 写 "data:<mt>;base64,<data>"。data 引用原文时直接复制，不解码。
func appendDataURL(dst []byte, mt string, data ir.Str) []byte {
	dst = append(dst, `"data:`...)
	dst = jsonw.AppendEscaped(dst, mt)
	dst = append(dst, ";base64,"...)
	dst = data.AppendInner(dst)
	return append(dst, '"')
}

// thinking 把带 Ext[responses] 的思考块还原成 reasoning 项（docs/host.md 第八节）。
//
// 签名里的账号标记（acct）和这次的账号不同时丢掉这块：推断加密推理内容按账号绑定，
// 换号后原样带回会让上游回 400 invalid_encrypted_content（设计稿 5.5）。
// 签名里没有账号标记，或这次没有账号名（单测、rules test），不比。
//
// 和 docs/host.md 的差异：不写 id。sub2api 在 store=false 时一律删掉 reasoning 项的 id，
// 理由是带 rs_ 开头的 id 会让上游回 404（Item not found），并注明对 chatgpt.com 核实过
// （openai_codex_transform.go，issue #1957）。CPA 也不写 id。
//
// encrypted_content 是 JSON 字符串原文，直接复制，不解码再写。
func (e *Encoder) thinking(path Loc, role ir.Role, b ir.Block) {
	if role != ir.RoleAssistant {
		e.Drop(path.String(), "delete", "block.thinking", "思考块只能在 assistant 消息里")
		return
	}
	x, ok := b.Ext[e.Format()]
	enc := NonEmptyString(x.Known["encrypted_content"])
	switch {
	case !ok || enc == nil:
		e.Drop(path.String(), "delete", "thinking.signature", "签名来自别家格式")
		return
	case x.Model != "" && x.Model != e.Req.Model:
		e.Drop(path.String(), "delete", "thinking.signature", "签名来自另一个模型")
		return
	case e.OtherAccount(x.Known):
		e.Drop(path.String(), "delete", "thinking.signature", "签名来自另一个账号")
		return
	}
	e.item()
	e.B = append(e.B, `{"type":"reasoning","summary":[`...)
	if !b.Text.IsEmpty() {
		e.B = AppendTextPart(e.B, "summary_text", b.Text)
	}
	e.B = append(e.B, `],"encrypted_content":`...)
	e.B = append(e.B, enc...)
	e.B = append(e.B, '}')
}

// nonEmptyString 返回 raw 去掉首尾空白后的字面量；raw 不是 JSON 字符串、或是空串时返回 nil。
func NonEmptyString(raw json.RawMessage) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) <= 2 || raw[0] != '"' {
		return nil
	}
	return raw
}

// otherAccount 报告签名里的账号标记是不是别的账号的。
func (e *Encoder) OtherAccount(known map[string]json.RawMessage) bool {
	tag := KnownString(known, "acct")
	return tag != "" && e.Req.Account != "" && tag != ir.AcctTag(e.Req.Account)
}

func KnownString(m map[string]json.RawMessage, k string) string {
	return jsonv.StringOf(m[k])
}

// toolUse 写 function_call。arguments 是“参数 JSON 写成字符串”；参数为空或 null 时写 "{}"。
func (e *Encoder) toolUse(path Loc, b ir.Block) {
	if b.ToolUse == nil {
		e.Drop(path.String(), "delete", "block.tool_use", "tool_use 块缺内容")
		return
	}
	e.item()
	e.B = append(e.B, `{"type":"function_call"`...)
	e.B = AppendStr(e.B, "call_id", CallID(b.ToolUse.ID))
	e.B = AppendStr(e.B, "name", e.ToolName(b.ToolUse.Name))
	e.B = AppendKey(e.B, false, "arguments")
	args := bytes.TrimSpace(b.ToolUse.Input)
	if len(args) == 0 || string(args) == "null" {
		e.B = append(e.B, `"{}"`...)
	} else {
		e.B = jsonw.AppendQuotedBytes(e.B, args)
	}
	e.B = append(e.B, '}')
}

// withoutEmptyText 去掉工具结果里的空文字块：和 Chat 一样，别把空文本写成单独的内容部分。
func withoutEmptyText(bs []ir.Block) []ir.Block {
	hasEmpty := false
	for i := range bs {
		if bs[i].Kind == ir.KindText && bs[i].Text.IsEmpty() {
			hasEmpty = true
			break
		}
	}
	if !hasEmpty {
		return bs
	}
	out := make([]ir.Block, 0, len(bs))
	for _, b := range bs {
		if b.Kind == ir.KindText && b.Text.IsEmpty() {
			continue
		}
		out = append(out, b)
	}
	return out
}

// toolResult 写 function_call_output。内容只有一段文字时写成字符串；
// 有几段、或有图片文件时写成内容部分的数组（照 CPA）。
// responses 格式没有 is_error：为真时在第一段文字前加 ErrorPrefix（没有文字就补一段），丢弃清单记一条改写。
func (e *Encoder) toolResult(path Loc, b ir.Block) {
	tr := b.ToolResult
	if tr == nil {
		e.Drop(path.String(), "delete", "block.tool_result", "tool_result 块缺内容")
		return
	}
	content := withoutEmptyText(tr.Content)
	prefixAt := -1
	if tr.IsError {
		content, prefixAt = MarkError(content)
		e.DropRoutine(path.Sub("tool_result.is_error"), "rewrite", "tool_result.is_error", "responses 格式没有这个字段，改成输出前加 "+ErrorPrefix)
	}
	e.item()
	e.B = append(e.B, `{"type":"function_call_output"`...)
	e.B = AppendStr(e.B, "call_id", CallID(tr.ToolUseID))
	e.B = AppendKey(e.B, false, "output")
	e.ToolOutput(path, content, prefixAt)
	e.B = append(e.B, '}')
}

// ErrorPrefix 和 MarkError 是 OpenAI 格式共用的工具错误前缀写法（sdk/format/openai）。
// 保留这里的导出名，给已有转换器（例 conv/codex）用。
const ErrorPrefix = openai.ErrorPrefix

func MarkError(content []ir.Block) ([]ir.Block, int) { return openai.MarkError(content) }

// appendResultText 写一段工具结果的文字；prefix 为真时前面加 errorPrefix。
func appendResultText(dst []byte, s ir.Str, prefix bool) []byte {
	if !prefix {
		return s.AppendJSON(dst)
	}
	dst = append(dst, '"')
	dst = append(dst, ErrorPrefix...)
	dst = s.AppendInner(dst)
	return append(dst, '"')
}

func (e *Encoder) ToolOutput(path Loc, content []ir.Block, prefixAt int) {
	if len(content) == 0 {
		e.B = append(e.B, `""`...)
		return
	}
	if len(content) == 1 && content[0].Kind == ir.KindText {
		e.B = appendResultText(e.B, content[0].Text, prefixAt == 0)
		return
	}
	e.B = append(e.B, '[')
	n := 0
	for i, c := range content {
		cpath := path.content(i)
		e.DropExt(cpath, c.Ext)
		if c.Kind == ir.KindText {
			n = e.sep(n)
			e.B = append(e.B, `{"type":"input_text","text":`...)
			e.B = appendResultText(e.B, c.Text, prefixAt == i)
			e.B = append(e.B, '}')
			continue
		}
		p, ok := MediaPlan(c)
		if !ok {
			e.Drop(cpath.String(), "delete", "block."+string(c.Kind), "responses 格式放不下这种工具结果")
			continue
		}
		n = e.sep(n)
		e.B = p.Append(e.B, c.Media)
	}
	e.B = append(e.B, ']')
}

// sep 在数组的第 n 个元素前写逗号（n > 0 时），返回 n+1。
func (e *Encoder) sep(n int) int {
	if n > 0 {
		e.B = append(e.B, ',')
	}
	return n + 1
}
