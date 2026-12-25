package chat

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"rosetta/sdk/format/openai"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/schema"
	"rosetta/sdk/llm/toolname"
)

// 上游方向：中间格式 → chat 请求。字段对照照 CPA openai_claude_request.go（Claude 请求 → chat 请求）：
//
//	System                    → 第一条 {"role":"system","content":…}（几段文字用空行连起来）
//	system 角色的消息          → {"role":"system"}
//	user 消息的文字、图片、文件 → {"role":"user","content":…}：只有一段文字时写字符串，否则写内容部分的数组
//	                            （image_url 写 data URL 或网址；file 写 file_data 的 data URL 或 file_id）
//	user 消息的 tool_result   → 配对后按调用顺序写成连续的 {"role":"tool","tool_call_id","content"}，再写提升出来的图片/文件
//	                            和剩下的 user 内容（chat 的 tool 消息只收文字；is_error 写成 "Error: " 前缀）
//	assistant 消息            → {"role":"assistant","content":文字,"reasoning_content":思考文字,"tool_calls":[…]}
//	                            （reasoning_content 按 reasoning_passback 策略回传；签名丢掉）
//	Tools（function）         → {"type":"function","function":{"name","description","parameters"}}；名字超过 64 字节时缩短
//	ToolChoice                → auto、none、required（any）、{"type":"function","function":{"name"}}（tool）
//	ParallelTools             → parallel_tool_calls
//	OutputFormat              → response_format {"type":"json_schema","json_schema":{"name","schema","strict"}}
//	Thinking                  → reasoning_effort：adaptive 写档位（xhigh、max 写 high）；budget 按 2048、16384 分 low、medium、high；
//	                            off 和“上游自己定”不写（兼容接口不一定收 none，推断）
//	MaxTokens、Sampling        → max_tokens、temperature、top_p、stop
//	                          → 一律 "stream":true,"stream_options":{"include_usage":true}（要用量）
//
// 网页搜索工具报错（chat 没有）；opaque 工具、opaque 块（别家格式的）、思考块的签名丢掉，进丢弃清单。
// 选项：max_tool_name 是工具名最大长度；reasoning_passback 控制思考回传（tool_calls 默认、always、never）。

// 思考回传策略。
const (
	ReasoningToolCalls = "tool_calls"
	ReasoningAlways    = "always"
	ReasoningNever     = "never"
)

// EncodeOptions 是 Chat 上游编码选项。零值用默认：工具名上限 64、思考回传 tool_calls。
type EncodeOptions struct {
	MaxToolName       int
	ReasoningPassback string
}

func (o EncodeOptions) maxName() int {
	if o.MaxToolName > 0 {
		return o.MaxToolName
	}
	return 64
}

func (o EncodeOptions) passback() string {
	switch o.ReasoningPassback {
	case ReasoningAlways, ReasoningNever:
		return o.ReasoningPassback
	}
	return ReasoningToolCalls
}

func (Codec) encodeRequest(r *ir.Request, opts EncodeOptions) ([]byte, ir.Dropped, error) {
	for _, t := range r.Tools {
		if t.Kind == ir.ToolWebSearch {
			return nil, nil, errWebSearch
		}
	}
	view := normalizeForChat(r, opts.passback())
	e := &encoder{req: r, drops: view.drops}
	e.names, r.ToolNames = toolname.ShortToolNames(r, opts.maxName())
	e.b = make([]byte, 0, 1024+sizeHint(r))
	e.b = append(e.b, `{"model":`...)
	e.b = jsonw.AppendQuoted(e.b, r.Model)
	e.b = append(e.b, `,"messages":[`...)
	e.system()
	for i := range view.messages {
		e.viewMessage(&view.messages[i])
	}
	e.b = append(e.b, ']')
	e.tools()
	e.params()
	e.b = append(e.b, `,"stream":true,"stream_options":{"include_usage":true}}`...)
	return e.b, e.drops, nil
}

// errWebSearch 是请求带网页搜索工具时回的错（回客户端 400）。
var errWebSearch = errors.New("chat 格式的上游不支持网页搜索工具")

// encoder 是一次 encodeRequest 的状态。
type encoder struct {
	req   *ir.Request
	names map[string]string // 原名 → 短名；没有超长的名字时为 nil
	b     []byte
	n     int // messages 里已经写的条数
	drops ir.Dropped
}

func (e *encoder) drop(path, action, what, reason string) {
	e.drops = append(e.drops, ir.Drop{Path: path, Action: action, What: what, Reason: reason})
}

func (e *encoder) toolName(n string) string {
	if s, ok := e.names[n]; ok {
		return s
	}
	return n
}

// sizeHint 估请求体的大小：文字、参数、schema 的字节数。
func sizeHint(r *ir.Request) int {
	n := 0
	for _, b := range r.System {
		n += len(b.Text.String())
	}
	for _, m := range r.Messages {
		for _, b := range m.Blocks {
			n += 32 + len(b.Text.String())
			if b.ToolUse != nil {
				n += len(b.ToolUse.Input)
			}
			if b.ToolResult != nil {
				for _, c := range b.ToolResult.Content {
					n += len(c.Text.String())
				}
			}
			if b.Media != nil {
				n += len(b.Media.Data.String()) + len(b.Media.URL)
			}
		}
	}
	for _, t := range r.Tools {
		n += 64 + len(t.Description.String()) + len(t.Schema)
	}
	return n
}

// msgStart 写一条消息的开头 {"role":…，不收尾。
func (e *encoder) msgStart(role string) {
	if e.n > 0 {
		e.b = append(e.b, ',')
	}
	e.n++
	e.b = append(e.b, `{"role":"`...)
	e.b = append(e.b, role...)
	e.b = append(e.b, '"')
}

// joinText 把几段文字写成一个 JSON 字符串，用 sep 连（sep 是已转义的）。
func (e *encoder) joinText(bs []ir.Block, sep string) {
	e.b = append(e.b, '"')
	first := true
	for _, b := range bs {
		if b.Kind != ir.KindText || b.Text.IsEmpty() {
			continue
		}
		if !first {
			e.b = append(e.b, sep...)
		}
		first = false
		e.b = b.Text.AppendInner(e.b)
	}
	e.b = append(e.b, '"')
}

// system 写系统提示：一条 system 消息，几段用空行连起来。没有文字时不写。
func (e *encoder) system() {
	has := false
	for i, b := range e.req.System {
		switch {
		case b.Kind == ir.KindText && !b.Text.IsEmpty():
			has = true
		case b.Kind != ir.KindText:
			e.drop("system["+strconv.Itoa(i)+"]", "delete", "block."+string(b.Kind), "chat 的系统提示只收文字")
		}
	}
	if !has {
		return
	}
	e.msgStart("system")
	e.b = append(e.b, `,"content":`...)
	e.joinText(e.req.System, `\n\n`)
	e.b = append(e.b, '}')
}

func (e *encoder) viewMessage(vm *viewMessage) {
	switch vm.role {
	case ir.RoleSystem:
		if len(vm.blocks) == 0 {
			return
		}
		e.msgStart("system")
		e.b = append(e.b, `,"content":`...)
		e.joinRefText(vm.blocks, `\n\n`)
		e.b = append(e.b, '}')
	case ir.RoleAssistant:
		e.assistantView(vm.blocks)
	case roleTool:
		e.toolView(vm)
	default:
		e.userView(vm.blocks)
	}
}

// joinRefText 把几条文字块写成一个 JSON 字符串，用 sep 连。
func (e *encoder) joinRefText(bs []blockRef, sep string) {
	e.b = append(e.b, '"')
	first := true
	for _, ref := range bs {
		if ref.block.Kind != ir.KindText || ref.block.Text.IsEmpty() {
			continue
		}
		if !first {
			e.b = append(e.b, sep...)
		}
		first = false
		e.b = ref.block.Text.AppendInner(e.b)
	}
	e.b = append(e.b, '"')
}

func (e *encoder) userView(bs []blockRef) {
	if len(bs) == 0 {
		return
	}
	if len(bs) == 1 && bs[0].block.Kind == ir.KindText {
		e.msgStart("user")
		e.b = append(e.b, `,"content":`...)
		e.b = bs[0].block.Text.AppendJSON(e.b)
		e.b = append(e.b, '}')
		return
	}
	e.msgStart("user")
	e.b = append(e.b, `,"content":[`...)
	k := 0
	for _, ref := range bs {
		if !e.part(ref.path, ref.block, k == 0) {
			continue
		}
		k++
	}
	e.b = append(e.b, "]}"...)
}

func (e *encoder) toolView(vm *viewMessage) {
	e.msgStart("tool")
	e.b = append(e.b, `,"tool_call_id":`...)
	e.b = jsonw.AppendQuoted(e.b, vm.toolCallID)
	e.b = append(e.b, `,"content":`...)
	hasText := false
	for _, ref := range vm.blocks {
		if ref.block.Kind == ir.KindText && !ref.block.Text.IsEmpty() {
			hasText = true
			break
		}
	}
	if !hasText {
		if vm.isError {
			e.b = append(e.b, '"')
			e.b = append(e.b, strings.TrimSpace(openai.ErrorPrefix)...)
			e.b = append(e.b, '"')
		} else {
			e.b = append(e.b, `""`...)
		}
		e.b = append(e.b, '}')
		return
	}
	e.b = append(e.b, '"')
	if vm.isError {
		e.b = append(e.b, openai.ErrorPrefix...)
	}
	first := true
	for _, ref := range vm.blocks {
		if ref.block.Kind != ir.KindText || ref.block.Text.IsEmpty() {
			continue
		}
		if !first {
			e.b = append(e.b, `\n`...)
		}
		first = false
		e.b = ref.block.Text.AppendInner(e.b)
	}
	e.b = append(e.b, '"')
	e.b = append(e.b, '}')
}

func (e *encoder) assistantView(bs []blockRef) {
	var hasText, hasThink, hasCall bool
	for _, ref := range bs {
		b := ref.block
		switch b.Kind {
		case ir.KindText:
			hasText = hasText || !b.Text.IsEmpty()
		case ir.KindThinking:
			hasThink = hasThink || !b.Text.IsEmpty()
		case ir.KindToolUse:
			hasCall = hasCall || b.ToolUse != nil
		}
	}
	if !hasText && !hasThink && !hasCall {
		return
	}
	e.msgStart("assistant")
	e.b = append(e.b, `,"content":`...)
	switch {
	case hasText:
		e.joinRefText(bs, "")
	case hasCall:
		e.b = append(e.b, "null"...)
	default:
		e.b = append(e.b, `""`...)
	}
	if hasThink {
		e.b = append(e.b, `,"reasoning_content":"`...)
		first := true
		for _, ref := range bs {
			if ref.block.Kind != ir.KindThinking || ref.block.Text.IsEmpty() {
				continue
			}
			if !first {
				e.b = append(e.b, `\n`...)
			}
			first = false
			e.b = ref.block.Text.AppendInner(e.b)
		}
		e.b = append(e.b, '"')
	}
	if hasCall {
		e.toolCalls(bs)
	}
	e.b = append(e.b, '}')
}

// toolCalls 写 assistant 消息的 tool_calls。参数 JSON 写成字符串。
func (e *encoder) toolCalls(bs []blockRef) {
	e.b = append(e.b, `,"tool_calls":[`...)
	k := 0
	for _, ref := range bs {
		b := ref.block
		if b.Kind != ir.KindToolUse || b.ToolUse == nil {
			continue
		}
		if k > 0 {
			e.b = append(e.b, ',')
		}
		k++
		args := b.ToolUse.Input
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		e.b = append(e.b, `{"id":`...)
		e.b = jsonw.AppendQuoted(e.b, b.ToolUse.ID)
		e.b = append(e.b, `,"type":"function","function":{"name":`...)
		e.b = jsonw.AppendQuoted(e.b, e.toolName(b.ToolUse.Name))
		e.b = append(e.b, `,"arguments":`...)
		e.b = jsonw.AppendQuotedBytes(e.b, compact(args))
		e.b = append(e.b, "}}"...)
	}
	e.b = append(e.b, ']')
}

// part 写一个内容部分。写不了的进丢弃清单，返回 false。
func (e *encoder) part(path string, b ir.Block, first bool) bool {
	start := len(e.b)
	if !first {
		e.b = append(e.b, ',')
	}
	switch {
	case b.Kind == ir.KindText:
		e.b = append(e.b, `{"type":"text","text":`...)
		e.b = b.Text.AppendJSON(e.b)
		e.b = append(e.b, '}')
	case b.Kind == ir.KindImage && b.Media != nil && (b.Media.URL != "" || !b.Media.Data.IsEmpty()):
		e.b = append(e.b, `{"type":"image_url","image_url":{"url":`...)
		e.appendURL(b.Media)
		if d := b.Ext[llm.FormatChat].Known["detail"]; len(d) > 0 {
			e.b = append(e.b, `,"detail":`...)
			e.b = append(e.b, d...)
		}
		e.b = append(e.b, "}}"...)
	case b.Kind == ir.KindDocument && b.Media != nil && (b.Media.FileID != "" || !b.Media.Data.IsEmpty()):
		e.filePart(b)
	case b.Kind == ir.KindOpaque && b.Ext[llm.FormatChat].Shape["opaque"] == "part":
		e.appendOpaque(b.Ext[llm.FormatChat].Known)
	default:
		e.b = e.b[:start]
		e.drop(path, "delete", "block."+string(b.Kind), "chat 格式表示不了这种内容")
		return false
	}
	return true
}

// filePart 写文件部分：{"type":"file","file":{"file_id" 或 "file_data", "filename"}}。
func (e *encoder) filePart(b ir.Block) {
	e.b = append(e.b, `{"type":"file","file":{`...)
	if b.Media.FileID != "" {
		e.b = append(e.b, `"file_id":`...)
		e.b = jsonw.AppendQuoted(e.b, b.Media.FileID)
	} else {
		e.b = append(e.b, `"file_data":`...)
		e.appendURL(b.Media)
	}
	if fn := b.Ext[llm.FormatChat].Known["filename"]; len(fn) > 0 {
		e.b = append(e.b, `,"filename":`...)
		e.b = append(e.b, fn...)
	}
	e.b = append(e.b, "}}"...)
}

// appendURL 写图片、文件的地址：网址原样，数据写成 data URL（data:<类型>;base64,<数据>）。
func (e *encoder) appendURL(m *ir.Media) {
	if m.URL != "" {
		e.b = jsonw.AppendQuoted(e.b, m.URL)
		return
	}
	e.b = append(e.b, `"data:`...)
	e.b = jsonw.AppendEscaped(e.b, m.MediaType)
	e.b = append(e.b, ";base64,"...)
	e.b = m.Data.AppendInner(e.b)
	e.b = append(e.b, '"')
}

// appendOpaque 把 chat 入口原样保管的内容部分写回（键按名字排，值是原文）。
func (e *encoder) appendOpaque(known map[string]json.RawMessage) {
	keys := make([]string, 0, len(known))
	for k := range known {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	e.b = append(e.b, '{')
	for i, k := range keys {
		if i > 0 {
			e.b = append(e.b, ',')
		}
		e.b = jsonw.AppendQuoted(e.b, k)
		e.b = append(e.b, ':')
		e.b = append(e.b, known[k]...)
	}
	e.b = append(e.b, '}')
}

// compact 去掉参数 JSON 里的空白（参数写成字符串时少带换行）；本来就紧凑的原样返回。
func compact(raw json.RawMessage) []byte {
	n, err := jsonv.Parse(raw)
	if err != nil || n.IsCompact() {
		return raw
	}
	return n.AppendCompact(nil)
}

// tools 写 tools、tool_choice、parallel_tool_calls。只有函数工具写进去；别的丢掉。
// 工具参数走通用的 schema.FunctionParameters；没有可用工具时不写 tool_choice 和 parallel_tool_calls。
func (e *encoder) tools() {
	k := 0
	for i, t := range e.req.Tools {
		if t.Kind != ir.ToolFunction {
			e.drop("tools["+strconv.Itoa(i)+"]", "delete", "tool."+string(t.Kind), "chat 格式只有函数工具")
			continue
		}
		if k == 0 {
			e.b = append(e.b, `,"tools":[`...)
		} else {
			e.b = append(e.b, ',')
		}
		k++
		e.b = append(e.b, `{"type":"function","function":{"name":`...)
		e.b = jsonw.AppendQuoted(e.b, e.toolName(t.Name))
		if !t.Description.IsEmpty() {
			e.b = append(e.b, `,"description":`...)
			e.b = t.Description.AppendJSON(e.b)
		}
		e.b = append(e.b, `,"parameters":`...)
		e.b = append(e.b, schema.FunctionParameters(t.Schema)...)
		if s := t.Ext[llm.FormatChat].Known["strict"]; len(s) > 0 {
			e.b = append(e.b, `,"strict":`...)
			e.b = append(e.b, s...)
		}
		e.b = append(e.b, "}}"...)
	}
	if k == 0 {
		if e.req.ToolChoice.Mode != "" {
			e.drop("tool_choice", "delete", "tool_choice", "没有可用工具，不写 tool_choice")
		}
		return
	}
	e.b = append(e.b, ']')
	if tc := e.req.ToolChoice; tc.Mode != "" {
		write := true
		if tc.Mode == "tool" && !e.visibleToolNamed(tc.Name) {
			write = false
			e.drop("tool_choice", "delete", "tool_choice", "指定的工具不在工具表里")
		}
		if write {
			switch tc.Mode {
			case "auto", "none":
				e.b = jsonw.AppendStr(e.b, "tool_choice", tc.Mode)
			case "any":
				e.b = jsonw.AppendStr(e.b, "tool_choice", "required")
			case "tool":
				e.b = append(e.b, `,"tool_choice":{"type":"function","function":{"name":`...)
				e.b = jsonw.AppendQuoted(e.b, e.toolName(tc.Name))
				e.b = append(e.b, "}}"...)
			}
		}
	}
	if p := e.req.ParallelTools; p != nil {
		e.b = append(e.b, `,"parallel_tool_calls":`...)
		e.b = strconv.AppendBool(e.b, *p)
	}
}

func (e *encoder) visibleToolNamed(name string) bool {
	if name == "" {
		return false
	}
	for _, t := range e.req.Tools {
		if t.Kind == ir.ToolFunction && t.Name == name {
			return true
		}
	}
	return false
}

// params 写 max_tokens、采样参数、reasoning_effort、response_format。
func (e *encoder) params() {
	r := e.req
	if r.MaxTokens > 0 {
		e.b = append(e.b, `,"max_tokens":`...)
		e.b = strconv.AppendInt(e.b, int64(r.MaxTokens), 10)
	}
	if t := r.Sampling.Temperature; t != nil {
		e.b = append(e.b, `,"temperature":`...)
		e.b = strconv.AppendFloat(e.b, *t, 'g', -1, 64)
	}
	if t := r.Sampling.TopP; t != nil {
		e.b = append(e.b, `,"top_p":`...)
		e.b = strconv.AppendFloat(e.b, *t, 'g', -1, 64)
	}
	if len(r.Sampling.Stop) > 0 {
		e.b = append(e.b, `,"stop":[`...)
		for i, s := range r.Sampling.Stop {
			if i > 0 {
				e.b = append(e.b, ',')
			}
			e.b = jsonw.AppendQuoted(e.b, s)
		}
		e.b = append(e.b, ']')
	}
	if eff := e.effort(); eff != "" {
		e.b = jsonw.AppendStr(e.b, "reasoning_effort", eff)
	}
	if len(r.OutputFormat) > 0 {
		e.responseFormat()
	}
}

// effort 按思考参数定 reasoning_effort。空串表示不写。
func (e *encoder) effort() string {
	t := e.req.Thinking
	switch t.Mode {
	case ir.ThinkAdaptive:
		switch t.Effort {
		case "minimal", "low", "medium", "high":
			return string(t.Effort)
		case "":
			return ""
		}
		e.drop("thinking.effort", "rewrite", "thinking.effort", "chat 格式的档位到 high 为止，"+string(t.Effort)+" 换成 high")
		return "high"
	case ir.ThinkBudget:
		switch n := t.Budget; {
		case n <= 0:
			e.drop("thinking.budget", "delete", "thinking.budget", "chat 格式没有“上游自己定”和预算 0，不写 reasoning_effort")
			return ""
		case n < 2048:
			return "low"
		case n < 16384:
			return "medium"
		}
		return "high"
	case ir.ThinkOff:
		e.drop("thinking.mode", "delete", "thinking.mode", "兼容接口不一定收 reasoning_effort: none，不写")
	}
	return ""
}

// responseFormat 写结构化输出。OutputFormat 可以是 schema 本身，也可以是 {type: json_schema, name, schema, strict} 整个对象。
func (e *encoder) responseFormat() {
	of := e.req.OutputFormat
	name, schema, strict := "output", []byte(of), []byte(nil)
	if n, err := jsonv.Parse(of); err == nil && jsonv.StrField(n, "type") == "json_schema" {
		name = firstNonEmpty(jsonv.StrField(n, "name"), name)
		if s := n.Get("schema"); s != nil && s.Kind() == jsonv.KindObject {
			schema = rawOf(s)
		}
		if s := n.Get("strict"); s != nil && s.Kind() == jsonv.KindBool {
			strict = rawOf(s)
		}
	}
	e.b = append(e.b, `,"response_format":{"type":"json_schema","json_schema":{"name":`...)
	e.b = jsonw.AppendQuoted(e.b, name)
	e.b = append(e.b, `,"schema":`...)
	e.b = append(e.b, schema...)
	if strict != nil {
		e.b = append(e.b, `,"strict":`...)
		e.b = append(e.b, strict...)
	}
	e.b = append(e.b, "}}"...)
}
