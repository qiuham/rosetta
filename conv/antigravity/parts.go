package antigravity

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// contents 的写法（照 agy 1.5.16，样本 p-unset、tui-unset）：
//
//	用户回合：      {"role":"user","parts":[{"text":包好的文字},inlineData…]}（包法见 agy.go；第一个回合开头是客户端的系统提示）
//	模型回合：      {"role":"model","parts":[part…]}；一个 part 都没有的不写
//	工具结果：      {"role":"model","parts":[functionResponse…]}（agy 把工具结果放在 model 一项里，样本 p-unset/tool/024）
//	-p 的重启消息： {"role":"user","parts":[{"text":资源 system_message}]}，第二个用户回合起每个回合后面一条
//	文字：          {"text":…,"thoughtSignature"?}
//	思考：          {"text"?,"thought":true,"thoughtSignature"}
//	图片、文件：    {"inlineData":{"mimeType","data"}}
//	工具调用：      {"functionCall":{"id"?,"name","args"},"thoughtSignature"?}
//	工具结果：      {"functionResponse":{"id"?,"name","response":{"output":文字},"parts"?:[inlineData…]}}

// content 是正在写的一条消息：第一个 part 到了才写消息头。
type content struct {
	role   string
	open   bool
	nParts int
}

// clientPrompt 是客户端的系统提示：系统提示的文字段（已按 system_prompt 选项改过），加对话里 role 是 system 的消息的文字
// （Claude Code 2.1.331 把环境说明放在第二条消息，role: system），用空行连起来。都挪进第一条用户消息的开头。
func (e *encoder) clientPrompt() string {
	var parts []string
	for i, b := range e.req.System {
		if b.Kind != ir.KindText {
			e.drop(at("system", i).String(), "delete", "system."+string(b.Kind), "antigravity 格式的系统提示只收文字")
			continue
		}
		e.dropExt(at("system", i), b.Ext)
		if !isBlank(b.Text) {
			parts = append(parts, b.Text.String())
		}
	}
	for mi, m := range e.req.Messages {
		if m.Role != ir.RoleSystem {
			continue
		}
		path := at("messages", mi)
		e.dropRoutine(path.sub("role"), "rewrite", "message.role.system", "照官方 agy 组装：对话里的系统消息挪进第一条用户消息开头")
		for bi, b := range m.Blocks {
			if b.Kind != ir.KindText {
				e.drop(path.block(bi).String(), "delete", "block."+string(b.Kind), "系统消息里只收文字")
				continue
			}
			if !isBlank(b.Text) {
				parts = append(parts, b.Text.String())
			}
		}
	}
	return strings.Join(parts, "\n\n")
}

// isToolResults 报告一条用户消息是不是工具结果（有 tool_result 块）。
func isToolResults(m *ir.Message) bool {
	for _, b := range m.Blocks {
		if b.Kind == ir.KindToolResult {
			return true
		}
	}
	return false
}

// contents 写 "contents":[…]（见文件开头）。先定每个用户回合的时刻（会话状态，agy.go 的 turnTimes）。
func (e *encoder) contents() {
	x := e.x
	var digests []uint64
	for i := range e.req.Messages {
		if m := &e.req.Messages[i]; m.Role == ir.RoleUser && !isToolResults(m) {
			digests = append(digests, turnDigest(m))
		}
	}
	times, st := turnTimes(x.prev, digests, x.start)
	x.state = st
	prompt := e.clientPrompt()
	e.b = append(e.b, `"contents":[`...)
	for mi := range e.req.Messages {
		m := &e.req.Messages[mi]
		path := at("messages", mi)
		switch {
		case m.Role == ir.RoleSystem:
			continue
		case m.Role == ir.RoleAssistant:
			cur := content{role: "model"}
			for bi, b := range m.Blocks {
				e.block(&cur, path.block(bi), m.Role, b)
			}
			if cur.open {
				e.b = append(e.b, ']', '}')
				e.modelTurns++
			}
		case isToolResults(m):
			e.toolResults(path, m)
		default:
			if e.humanTurns == 0 && e.nContents > 0 && prompt != "" {
				e.promptOnly(prompt) // 第一个用户回合前面已经有别的项：客户端的系统提示单独一项，放最前面（推断）
				prompt = ""
			}
			e.humanTurn(path, m, times[e.humanTurns], prompt)
			prompt = ""
		}
		e.dropExt(path, m.Ext)
	}
	if prompt != "" { // 没有用户回合
		e.promptOnly(prompt)
	}
	e.b = append(e.b, ']')
}

// openContent 写一项的开头 {"role":…,"parts":[。
func (e *encoder) openContent(role string) {
	if e.nContents > 0 {
		e.b = append(e.b, ',')
	}
	e.nContents++
	e.b = append(e.b, `{"role":"`...)
	e.b = append(e.b, role...)
	e.b = append(e.b, `","parts":[`...)
}

// appendClient 写客户端系统提示那一段（转义好，不带引号）：一句说明、换行、标签包着的原文、换行。说明和标签是选项
// agy.client_note、agy.client_tag（用户 11-24 提议、批；文字暂定）。
func appendClient(dst []byte, a *Agy, prompt string) []byte {
	dst = jsonw.AppendEscaped(dst, a.ClientNote)
	dst = append(dst, `\n<`...)
	dst = jsonw.AppendEscaped(dst, a.ClientTag)
	dst = append(dst, `>\n`...)
	dst = jsonw.AppendEscaped(dst, prompt)
	dst = append(dst, `\n</`...)
	dst = jsonw.AppendEscaped(dst, a.ClientTag)
	return append(dst, `>\n`...)
}

// promptOnly 写只有客户端系统提示的一项（role user）。
func (e *encoder) promptOnly(prompt string) {
	e.openContent("user")
	e.b = append(e.b, `{"text":"`...)
	e.b = appendClient(e.b, e.x.agy, prompt)
	e.b = append(e.b, `"}]}`...)
}

// humanTurn 写一个用户回合（见 agy.go）：文字段用空行连起来放进 USER_REQUEST，图片、文件跟在后面；
// prompt 不空时（第一个回合）开头先写客户端的系统提示。-p 形状第二个回合起后面多一条重启消息。
func (e *encoder) humanTurn(path loc, m *ir.Message, t time.Time, prompt string) {
	x := e.x
	first := e.humanTurns == 0
	e.humanTurns++
	e.openContent("user")
	e.b = append(e.b, `{"text":"`...)
	if prompt != "" {
		e.b = appendClient(e.b, e.x.agy, prompt)
	}
	e.b = append(e.b, `<USER_REQUEST>\n`...)
	n := 0
	for bi, b := range m.Blocks {
		if b.Kind != ir.KindText {
			continue
		}
		if isBlank(b.Text) {
			e.dropRoutine(path.block(bi).String(), "delete", "text.blank", "空白文字和 (no content) 不发")
			continue
		}
		if n > 0 {
			e.b = append(e.b, `\n\n`...)
		}
		n++
		e.b = b.Text.AppendInner(e.b)
		e.dropExt(path.block(bi), b.Ext)
	}
	e.b = append(e.b, `\n</USER_REQUEST>\n<ADDITIONAL_METADATA>\n`...)
	e.b = x.p.metadata.append(e.b, map[string]string{holeTime: t.Format(time.RFC3339)})
	e.b = append(e.b, `\n</ADDITIONAL_METADATA>`...)
	if first {
		e.b = append(e.b, `\n<USER_SETTINGS_CHANGE>\n`...)
		e.b = x.p.settings.append(e.b, map[string]string{holeModel: x.agy.model(e.req.Model).Name})
		e.b = append(e.b, `\n</USER_SETTINGS_CHANGE>`...)
	}
	e.b = append(e.b, '"', '}')
	for bi, b := range m.Blocks {
		switch b.Kind {
		case ir.KindText:
		case ir.KindImage, ir.KindDocument:
			if b.Media == nil || b.Media.Data.IsEmpty() {
				e.drop(path.block(bi).String(), "delete", "block."+string(b.Kind), "antigravity 格式只收 base64 的图片和文件")
				continue
			}
			e.b = append(e.b, ',')
			e.b = appendInline(e.b, b.Media)
			e.dropExt(path.block(bi), b.Ext)
		default:
			e.drop(path.block(bi).String(), "delete", "block."+string(b.Kind), "用户回合里放不下这种块")
		}
	}
	e.b = append(e.b, ']', '}')
	if !x.tui && !first {
		e.openContent("user")
		e.b = append(e.b, `{"text":"`...)
		e.b = x.p.restart.append(e.b, map[string]string{holeTimestamp: t.UTC().Format(time.RFC3339)})
		e.b = append(e.b, `"}]}`...)
	}
}

// toolResults 写一条工具结果消息：工具结果放进一项 role model（functionResponse）；同一条消息里别的块（文字、图片）
// 跟在后面另一项 role user（推断：agy 没有这种样本）。
func (e *encoder) toolResults(path loc, m *ir.Message) {
	cur := content{role: "model"}
	for bi, b := range m.Blocks {
		if b.Kind == ir.KindToolResult {
			e.block(&cur, path.block(bi), m.Role, b)
		}
	}
	if cur.open {
		e.b = append(e.b, ']', '}')
	}
	rest := content{role: "user"}
	for bi, b := range m.Blocks {
		if b.Kind != ir.KindToolResult {
			e.block(&rest, path.block(bi), m.Role, b)
		}
	}
	if rest.open {
		e.b = append(e.b, ']', '}')
	}
}

// part 开始写消息的一个 part：消息还没开就先写消息头。
func (e *encoder) part(cur *content) {
	if !cur.open {
		e.openContent(cur.role)
		cur.open, cur.nParts = true, 0
	}
	if cur.nParts > 0 {
		e.b = append(e.b, ',')
	}
	cur.nParts++
}

func (e *encoder) block(cur *content, path loc, role ir.Role, b ir.Block) {
	switch b.Kind {
	case ir.KindText:
		e.text(cur, path, role, b)
	case ir.KindThinking:
		e.thinking(cur, path, role, b)
	case ir.KindImage, ir.KindDocument:
		if !e.media(cur, b) {
			e.drop(path.String(), "delete", "block."+string(b.Kind), "antigravity 格式只收 base64 的图片和文件")
			return
		}
	case ir.KindToolUse:
		e.toolUse(cur, path, b)
	case ir.KindToolResult:
		e.toolResult(cur, path, b)
	default:
		e.drop(path.String(), "delete", "block."+string(b.Kind), "antigravity 格式表示不了这种块")
		return
	}
	e.dropExt(path, b.Ext)
}

// isBlank 报告文字是不是空白，或 Claude Code 的占位 "(no content)"（照 sub2api 第 504 到 507 行，这两种不发）。
// 原文没有转义时直接看原文字节，不解码（热路径上每个文字块都要查）。
func isBlank(s ir.Str) bool {
	if s.IsEmpty() {
		return true
	}
	if raw := s.Node().Raw(); raw != nil {
		raw = bytes.TrimSpace(raw)
		if len(raw) >= 2 && bytes.IndexByte(raw, '\\') < 0 {
			t := bytes.TrimSpace(raw[1 : len(raw)-1])
			return len(t) == 0 || string(t) == "(no content)"
		}
	}
	t := strings.TrimSpace(s.String())
	return t == "" || t == "(no content)"
}

func (e *encoder) text(cur *content, path loc, role ir.Role, b ir.Block) {
	if isBlank(b.Text) {
		e.dropRoutine(path.String(), "delete", "text.blank", "空白文字和 (no content) 不发")
		return
	}
	e.part(cur)
	e.b = append(e.b, `{"text":`...)
	e.b = b.Text.AppendJSON(e.b)
	if role == ir.RoleAssistant {
		if sig := e.optionalSig(path, b); sig != nil {
			e.b = append(e.b, `,"thoughtSignature":`...)
			e.b = append(e.b, sig...)
		}
	}
	e.b = append(e.b, '}')
}

// thinking 写思考 part。签名用不了（别家格式、别的模型、别的账号）时整块丢掉；
// Claude 模型丢过思考块时，本请求不开思考（thinkingBudget）。
func (e *encoder) thinking(cur *content, path loc, role ir.Role, b ir.Block) {
	if role != ir.RoleAssistant {
		e.drop(path.String(), "delete", "block.thinking", "思考块只能在 assistant 消息里")
		return
	}
	sig, why := e.signature(b)
	if sig == nil {
		e.drop(path.String(), "delete", "thinking.signature", why)
		if e.claude {
			e.stripped = true
		}
		return
	}
	e.part(cur)
	e.b = append(e.b, '{')
	if !b.Text.IsEmpty() {
		e.b = append(e.b, `"text":`...)
		e.b = b.Text.AppendJSON(e.b)
		e.b = append(e.b, ',')
	}
	e.b = append(e.b, `"thought":true,"thoughtSignature":`...)
	e.b = append(e.b, sig...)
	e.b = append(e.b, '}')
}

// signature 取块上能用的签名（JSON 字符串字面量）。用不了时返回 nil 和原因。
//   - 没有 Ext[antigravity]，或里面没有 thoughtSignature：别家格式的（例如真 Claude 签名、Codex 推理）。
//   - 签名的模型和这次不同：签名按模型校验。
//   - 签名的账号标记和这次不同：推断签名按账号绑定（sub2api gemini_native_signature_cleaner.go 第 9 到 20 行）。
//     签名里没有账号标记、或这次没有账号名（单测、rules test）时不比。
func (e *encoder) signature(b ir.Block) ([]byte, string) {
	x, ok := b.Ext[e.format()]
	sig := nonEmptyString(x.Known["thoughtSignature"])
	switch {
	case !ok || sig == nil:
		return nil, "签名来自别家格式"
	case x.Model != "" && x.Model != e.req.Model:
		return nil, "签名来自另一个模型"
	}
	if tag := rawString(x.Known["acct"]); tag != "" && e.acct != "" && tag != e.acct {
		return nil, "签名来自另一个账号"
	}
	return sig, ""
}

// optionalSig 取文字上的签名。没有 Ext[antigravity] 的文字本来就没签名，不记丢弃；有但用不了时记一条。
func (e *encoder) optionalSig(path loc, b ir.Block) []byte {
	if _, ok := b.Ext[e.format()]; !ok {
		return nil
	}
	sig, why := e.signature(b)
	if sig == nil {
		e.drop(path.sub("ext.antigravity.known.thoughtSignature"), "delete", "text.signature", why)
	}
	return sig
}

// nonEmptyString 返回 raw 去掉首尾空白后的 JSON 字符串字面量；不是字符串、或是空串时返回 nil。
func nonEmptyString(raw json.RawMessage) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) <= 2 || raw[0] != '"' {
		return nil
	}
	return raw
}

// media 写 inlineData。只收 base64；URL、文件编号返回 false。
func (e *encoder) media(cur *content, b ir.Block) bool {
	m := b.Media
	if m == nil || m.Data.IsEmpty() {
		return false
	}
	e.part(cur)
	e.b = appendInline(e.b, m)
	return true
}

// appendInline 写 {"inlineData":{"mimeType":…,"data":…}}。
func appendInline(dst []byte, m *ir.Media) []byte {
	mt := m.MediaType
	if mt == "" {
		mt = "application/octet-stream"
	}
	dst = append(dst, `{"inlineData":{"mimeType":`...)
	dst = jsonw.AppendQuoted(dst, mt)
	dst = append(dst, `,"data":`...)
	dst = m.Data.AppendJSON(dst)
	return append(dst, '}', '}')
}

// toolUse 写 functionCall。签名：能用就带上；用不了或没有时，Gemini 模型补 DummySignature
// （Gemini 3 要求当前一轮的工具调用带签名），Claude 模型不带（照 sub2api 第 549 到 567 行）。
func (e *encoder) toolUse(cur *content, path loc, b ir.Block) {
	tu := b.ToolUse
	if tu == nil {
		e.drop(path.String(), "delete", "block.tool_use", "tool_use 块缺内容")
		return
	}
	name := e.toolName(tu.Name)
	if tu.ID != "" {
		if e.callNames == nil {
			e.callNames = map[string]string{}
		}
		e.callNames[tu.ID] = name
	}
	e.part(cur)
	e.b = append(e.b, `{"functionCall":{`...)
	if tu.ID != "" {
		e.b = append(e.b, `"id":`...)
		e.b = jsonw.AppendQuoted(e.b, tu.ID)
		e.b = append(e.b, ',')
	}
	e.b = append(e.b, `"name":`...)
	e.b = jsonw.AppendQuoted(e.b, name)
	e.b = append(e.b, `,"args":`...)
	var ok bool
	if e.b, ok = appendObject(e.b, tu.Input); !ok {
		e.drop(path.sub("tool_use.input"), "rewrite", "tool_use.input", "工具参数不是 JSON 对象，发 {}")
	}
	e.b = append(e.b, '}')
	sig, why := e.signature(b)
	switch {
	case sig != nil:
		e.b = append(e.b, `,"thoughtSignature":`...)
		e.b = append(e.b, sig...)
	case e.claude:
		if _, has := b.Ext[e.format()]; has {
			e.drop(path.sub("ext.antigravity.known.thoughtSignature"), "delete", "tool_use.signature", why)
		}
	default:
		e.b = jsonw.AppendStr(e.b, "thoughtSignature", e.x.agy.DummySignature)
		// 本来就没有签名（例如别家格式的历史）时按设计补，不记丢弃：每个工具调用记一条太多。
		if _, has := b.Ext[e.format()]; has {
			e.drop(path.sub("ext.antigravity.known.thoughtSignature"), "rewrite", "tool_use.signature", why+"，换成 "+e.x.agy.DummySignature)
		}
	}
	e.b = append(e.b, '}')
}

// isInline 报告工具结果里的这块能不能写成 inlineData：带 base64 数据的图片、文件。
func isInline(c ir.Block) bool {
	return (c.Kind == ir.KindImage || c.Kind == ir.KindDocument) && c.Media != nil && !c.Media.Data.IsEmpty()
}

// resultParts 写 functionResponse 的 "parts":[inlineData…]。
func (e *encoder) resultParts(content []ir.Block) {
	e.b = append(e.b, `,"parts":[`...)
	n := 0
	for _, c := range content {
		if isInline(c) {
			if n > 0 {
				e.b = append(e.b, ',')
			}
			n++
			e.b = appendInline(e.b, c.Media)
		}
	}
	e.b = append(e.b, ']')
}

// dropResultContent 记工具结果里写不了的块和附加信息。
func (e *encoder) dropResultContent(path loc, content []ir.Block) {
	for i, c := range content {
		cp := path.content(i)
		if c.Kind != ir.KindText && !isInline(c) {
			e.drop(cp.String(), "delete", "block."+string(c.Kind), "antigravity 格式放不下这种工具结果")
			continue
		}
		e.dropExt(cp, c.Ext)
	}
}

// toolResult 写 functionResponse。照 agy 1.5.16（样本 p-unset/tool/024）写 response.output；文字用换行连起来；
// 图片、base64 文件放进 functionResponse.parts（照 CPA antigravity_claude_request.go 第 653 到 724 行）。
// name 用前面同编号的工具调用的名字（Gemini 要 name）；找不到时用编号，记一条改写。
func (e *encoder) toolResult(cur *content, path loc, b ir.Block) {
	tr := b.ToolResult
	if tr == nil {
		e.drop(path.String(), "delete", "block.tool_result", "tool_result 块缺内容")
		return
	}
	name, ok := e.callNames[tr.ToolUseID]
	if !ok {
		name = tr.ToolUseID
		e.drop(path.sub("tool_result.tool_use_id"), "rewrite", "function_response.name", "找不到同编号的工具调用，用编号当函数名")
	}
	e.part(cur)
	e.b = append(e.b, `{"functionResponse":{`...)
	if tr.ToolUseID != "" {
		e.b = append(e.b, `"id":`...)
		e.b = jsonw.AppendQuoted(e.b, tr.ToolUseID)
		e.b = append(e.b, ',')
	}
	e.b = append(e.b, `"name":`...)
	e.b = jsonw.AppendQuoted(e.b, name)
	e.b = append(e.b, `,"response":{"output":"`...) // 照 agy：成功、出错都写 output（出错没有样本，推断）
	nText, nMedia := 0, 0
	for _, c := range tr.Content {
		switch {
		case c.Kind == ir.KindText:
			if nText > 0 {
				e.b = append(e.b, `\n`...)
			}
			nText++
			e.b = c.Text.AppendInner(e.b)
		case isInline(c):
			nMedia++
		}
	}
	e.b = append(e.b, '"', '}')
	if nMedia > 0 {
		e.resultParts(tr.Content)
	}
	e.dropResultContent(path, tr.Content)
	e.b = append(e.b, '}', '}')
}
