package responses

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"

	"rosetta/sdk/convert"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// encodeStream：中间格式事件 → Responses 流（或非流式的整个 response 对象）。
// 事件的种类和字段照 OpenAI Responses 流，做法照 sub2api apicompat/anthropic_to_responses_response.go
// （Anthropic 流 → Responses 流）：
//
//	message_start        → response.created
//	文字块               → message 输出项：output_item.added、content_part.added、output_text.delta…、
//	                       output_text.done、content_part.done；相邻、phase 相同的文字块是同一项的几个内容部分
//	思考块               → reasoning 输出项：output_item.added、reasoning_summary_part.added、
//	                       reasoning_summary_text.delta…、reasoning_summary_text.done、reasoning_summary_part.done、output_item.done
//	工具调用块           → function_call 输出项：output_item.added、function_call_arguments.delta…、
//	                       function_call_arguments.done、output_item.done
//	message_stop         → response.completed（max_tokens 是 response.incomplete，原因 max_output_tokens）
//
// 每个事件带 sequence_number；结束事件的 response.output 带全部输出项（OpenAI SDK 的 get_final_response 读它，
// sub2api 同文件 makeResponsesCompletedEvent 的注释）。输出项编号由回复编号和序号拼出，不用随机数（格式包不碰随机数和时钟）。
//
// 签名（docs/host.md 第八节）：思考块带 Ext[responses] 的 encrypted_content 时原样写；带别家签名（例如 claude 的 signature、
// Antigravity 的 thoughtSignature）时写成 ir.PackSig 的 rs1. 包。别家签名挂在文字、工具调用块上时，
// 那一项后面补一个只有签名的 reasoning 项（dir=prev），客户端下一轮带回时 DecodeRequest 挂回去。
//
// 流式：第一个内容块开始以前，事件先攒着（Reset 丢掉，Fail 还能改状态码）。非流式：Close 时写出整个 response 对象。
func (Codec) encodeStream(out sink, stream bool) *replyEncoder {
	return &replyEncoder{out: out, stream: stream, rewrites: map[string]int{}}
}

// replyEncoder 把中间格式事件写成 responses 格式。一个请求一个。
type replyEncoder struct {
	out    sink
	stream bool

	headDone bool
	wrote    bool         // 流式：写过内容
	pending  []*sse.Event // 流式：内容到之前攒下的事件
	closed   bool

	started bool
	id      string // 回复编号，以 resp_ 开头
	model   string
	created int64
	seq     int

	items  [][]byte // 结束了的输出项（JSON），结束事件和非流式回复带上
	cur    *outItem
	usage  *ir.Usage
	stop   ir.StopReason
	ended  bool // 写过结束事件（或非流式时收到了 message_stop）
	failed bool

	rewrites map[string]int
}

// outItem 是开着的一个输出项。
type outItem struct {
	typ   string // message、reasoning、function_call
	index int    // output_index
	id    string
	phase string // message

	parts    [][]byte // message：结束了的内容部分（JSON）
	partOpen bool
	block    ir.BlockKind // 当前块的种类
	skip     bool         // 当前块客户端格式表示不了，整块不写
	text     []byte       // 当前内容部分或思考摘要的文字，已转义，不带引号
	summary  bool         // reasoning：开过摘要部分
	callID   string
	name     string
	args     []byte
	ext      ir.Ext // 当前块的附加信息（签名）
}

func (e *replyEncoder) Write(evs ...ir.Event) {
	for i := range evs {
		e.one(&evs[i])
	}
}

func (e *replyEncoder) one(ev *ir.Event) {
	if ev.Usage != nil {
		u := *ev.Usage
		e.usage = &u
	}
	switch ev.Kind {
	case ir.EvMessageStart:
		if ev.Message != nil {
			e.setMessage(ev.Message)
		}
		e.start()
	case ir.EvBlockStart:
		e.blockStart(ev.Block)
	case ir.EvBlockDelta:
		e.blockDelta(ev.Delta)
	case ir.EvBlockStop:
		e.blockStop()
	case ir.EvMessageDelta:
		e.stop = ev.Stop
	case ir.EvMessageStop:
		e.finish()
	case ir.EvError:
		if ev.Err != nil {
			e.StreamError(*ev.Err)
		}
	}
}

// setMessage 记下回复编号、模型、创建时刻。编号不以 resp_ 开头的加上 resp_。例子：msg_1 → resp_msg_1。
func (e *replyEncoder) setMessage(m *ir.MessageInfo) {
	if m.ID != "" {
		e.id = m.ID
		if !strings.HasPrefix(e.id, "resp_") {
			e.id = "resp_" + e.id
		}
	}
	if m.Model != "" {
		e.model = m.Model
	}
	if m.Created != 0 {
		e.created = m.Created
	}
}

// start 发 response.created。没收到 MessageStart 就先来了块时，也补一个。
func (e *replyEncoder) start() {
	if e.started {
		return
	}
	e.started = true
	if e.id == "" {
		e.id = "resp_"
	}
	b := e.eventHead("response.created")
	b = append(b, `,"response":`...)
	b = e.appendResponse(b, "in_progress", "")
	e.emit("response.created", append(b, '}'))
}

// eventHead 写 {"type":<名字>,"sequence_number":<n>，不收尾。
func (e *replyEncoder) eventHead(name string) []byte {
	b := make([]byte, 0, 256)
	b = append(b, `{"type":"`...)
	b = append(b, name...)
	b = append(b, `","sequence_number":`...)
	b = strconv.AppendInt(b, int64(e.seq), 10)
	e.seq++
	return b
}

// itemHead 写 eventHead 加 output_index、item_id。
func (e *replyEncoder) itemHead(name string, it *outItem) []byte {
	b := e.eventHead(name)
	b = append(b, `,"output_index":`...)
	b = strconv.AppendInt(b, int64(it.index), 10)
	return AppendStr(b, "item_id", it.id)
}

// itemID 拼输出项编号：前缀 + 回复编号去掉 resp_ + 序号。例子：resp_abc 的第 2 项文字 → msg_abc_2。
func (e *replyEncoder) itemID(prefix string, index int) string {
	return prefix + "_" + strings.TrimPrefix(e.id, "resp_") + "_" + strconv.Itoa(index)
}

func (e *replyEncoder) blockStart(blk *ir.Block) {
	e.start()
	kind := ir.KindText
	var phase string
	var ext ir.Ext
	if blk != nil {
		kind, phase, ext = blk.Kind, blk.Phase, blk.Ext.Clone()
	}
	switch kind {
	case ir.KindText:
		if e.cur == nil || e.cur.typ != "message" || e.cur.phase != phase {
			e.closeItem()
			e.openItem(&outItem{typ: "message", phase: phase})
		}
		it := e.cur
		it.block, it.ext, it.partOpen, it.text = kind, ext, true, it.text[:0]
		b := e.itemHead("response.content_part.added", it)
		b = append(b, `,"content_index":`...)
		b = strconv.AppendInt(b, int64(len(it.parts)), 10)
		e.emit("response.content_part.added", append(b, `,"part":{"type":"output_text","annotations":[],"text":""}}`...))
	case ir.KindThinking:
		e.closeItem()
		e.openItem(&outItem{typ: "reasoning", block: kind, ext: ext})
	case ir.KindToolUse:
		e.closeItem()
		it := &outItem{typ: "function_call", block: kind, ext: ext}
		if blk.ToolUse != nil {
			it.callID, it.name = blk.ToolUse.ID, blk.ToolUse.Name
		}
		e.openItem(it)
	default:
		e.closeItem()
		e.rewrites["block."+string(kind)]++
		e.cur = &outItem{block: kind, skip: true}
	}
}

// openItem 开一个输出项，发 output_item.added。
func (e *replyEncoder) openItem(it *outItem) {
	it.index = len(e.items)
	prefix := map[string]string{"message": "msg", "reasoning": "rs", "function_call": "fc"}[it.typ]
	it.id = e.itemID(prefix, it.index) // 上游的推理项编号要到项结束才知道，不用：开始和结束事件的编号要一样
	e.cur = it
	b := e.eventHead("response.output_item.added")
	b = append(b, `,"output_index":`...)
	b = strconv.AppendInt(b, int64(it.index), 10)
	b = append(b, `,"item":`...)
	b = e.appendItem(b, it, "in_progress")
	e.emit("response.output_item.added", append(b, '}'))
}

func (e *replyEncoder) blockDelta(d ir.Delta) {
	it := e.cur
	if it == nil || it.skip {
		return
	}
	if len(d.Ext) > 0 {
		it.ext = mergeExt(it.ext, d.Ext.Clone())
	}
	switch {
	case d.Text != "" && it.typ == "message" && it.partOpen:
		it.text = jsonw.AppendEscaped(it.text, d.Text)
		b := e.itemHead("response.output_text.delta", it)
		b = append(b, `,"content_index":`...)
		b = strconv.AppendInt(b, int64(len(it.parts)), 10)
		b = AppendStr(b, "delta", d.Text)
		e.emit("response.output_text.delta", append(b, `,"logprobs":[]}`...))
	case d.Thinking != "" && it.typ == "reasoning":
		if !it.summary {
			it.summary = true
			b := e.itemHead("response.reasoning_summary_part.added", it)
			e.emit("response.reasoning_summary_part.added", append(b, `,"summary_index":0,"part":{"type":"summary_text","text":""}}`...))
		}
		it.text = jsonw.AppendEscaped(it.text, d.Thinking)
		b := e.itemHead("response.reasoning_summary_text.delta", it)
		b = append(b, `,"summary_index":0`...)
		b = AppendStr(b, "delta", d.Thinking)
		e.emit("response.reasoning_summary_text.delta", append(b, '}'))
	case d.ArgsJSON != "" && it.typ == "function_call":
		it.args = append(it.args, d.ArgsJSON...)
		b := e.itemHead("response.function_call_arguments.delta", it)
		b = AppendStr(b, "delta", d.ArgsJSON)
		e.emit("response.function_call_arguments.delta", append(b, '}'))
	}
}

// blockStop 结束当前块。文字块结束一个内容部分，项还开着；思考块、工具调用块结束整项。
// 文字、工具调用块带别家签名时，结束这一项，后面补一个只有签名的 reasoning 项。
func (e *replyEncoder) blockStop() {
	it := e.cur
	if it == nil {
		return
	}
	if it.skip {
		e.cur = nil
		return
	}
	switch it.typ {
	case "message":
		if !it.partOpen {
			return
		}
		e.endPart(it)
		if tail := e.signature(it.ext, "prev", string(ir.KindText)); tail != "" {
			e.closeItem()
			e.sigOnly(tail)
		}
	case "reasoning":
		e.closeItem()
	case "function_call":
		tail := e.signature(it.ext, "prev", string(ir.KindToolUse))
		e.closeItem()
		if tail != "" {
			e.sigOnly(tail)
		}
	}
}

// endPart 结束 message 项的当前内容部分：output_text.done、content_part.done。
func (e *replyEncoder) endPart(it *outItem) {
	part := append(make([]byte, 0, 48+len(it.text)), `{"type":"output_text","annotations":[],"text":"`...)
	part = append(part, it.text...)
	part = append(part, `"}`...)
	ci := strconv.AppendInt(nil, int64(len(it.parts)), 10)
	b := e.itemHead("response.output_text.done", it)
	b = append(b, `,"content_index":`...)
	b = append(b, ci...)
	b = append(b, `,"text":"`...)
	b = append(b, it.text...)
	e.emit("response.output_text.done", append(b, `","logprobs":[]}`...))
	b = e.itemHead("response.content_part.done", it)
	b = append(b, `,"content_index":`...)
	b = append(b, ci...)
	b = append(b, `,"part":`...)
	b = append(b, part...)
	e.emit("response.content_part.done", append(b, '}'))
	it.parts = append(it.parts, part)
	it.partOpen, it.text = false, nil
}

// closeItem 结束开着的输出项：收尾事件和 output_item.done，项写进 e.items。
func (e *replyEncoder) closeItem() {
	it := e.cur
	if it == nil {
		return
	}
	e.cur = nil
	if it.skip {
		return
	}
	switch it.typ {
	case "message":
		if it.partOpen {
			e.endPart(it)
		}
	case "reasoning":
		if it.summary {
			b := e.itemHead("response.reasoning_summary_text.done", it)
			b = append(b, `,"summary_index":0,"text":"`...)
			b = append(b, it.text...)
			e.emit("response.reasoning_summary_text.done", append(b, `"}`...))
			b = e.itemHead("response.reasoning_summary_part.done", it)
			b = append(b, `,"summary_index":0,"part":{"type":"summary_text","text":"`...)
			b = append(b, it.text...)
			e.emit("response.reasoning_summary_part.done", append(b, `"}}`...))
		}
	case "function_call":
		if len(it.args) == 0 {
			it.args = append(it.args, "{}"...)
		}
		b := e.itemHead("response.function_call_arguments.done", it)
		b = AppendStr(b, "name", it.name)
		b = AppendKey(b, false, "arguments")
		b = jsonw.AppendQuotedBytes(b, it.args)
		e.emit("response.function_call_arguments.done", append(b, '}'))
	}
	item := e.appendItem(nil, it, "completed")
	e.items = append(e.items, item)
	b := e.eventHead("response.output_item.done")
	b = append(b, `,"output_index":`...)
	b = strconv.AppendInt(b, int64(it.index), 10)
	b = append(b, `,"item":`...)
	b = append(b, item...)
	e.emit("response.output_item.done", append(b, '}'))
}

// sigOnly 写一个只有签名的 reasoning 项（摘要为空）。
func (e *replyEncoder) sigOnly(sig string) {
	it := &outItem{typ: "reasoning"}
	e.openItem(it)
	it.ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"encrypted_content": jsonString(sig)}}}
	e.closeItem()
}

// appendItem 写一个输出项对象。status 是 in_progress（output_item.added）或 completed。
func (e *replyEncoder) appendItem(b []byte, it *outItem, status string) []byte {
	b = append(b, `{"id":`...)
	b = jsonw.AppendQuoted(b, it.id)
	b = append(b, `,"type":"`...)
	b = append(b, it.typ...)
	b = append(b, '"')
	done := status == "completed"
	switch it.typ {
	case "message":
		b = AppendStr(b, "status", status)
		b = append(b, `,"role":"assistant"`...)
		if it.phase != "" {
			b = AppendStr(b, "phase", it.phase)
		}
		b = append(b, `,"content":[`...)
		if done {
			for i, p := range it.parts {
				if i > 0 {
					b = append(b, ',')
				}
				b = append(b, p...)
			}
		}
		b = append(b, ']')
	case "reasoning":
		b = append(b, `,"summary":[`...)
		if done && len(it.text) > 0 {
			b = append(b, `{"type":"summary_text","text":"`...)
			b = append(b, it.text...)
			b = append(b, `"}`...)
		}
		b = append(b, ']')
		if done {
			if sig := e.reasoningSig(it.ext); sig != nil {
				b = append(b, `,"encrypted_content":`...)
				b = append(b, sig...)
			}
		}
	case "function_call":
		b = AppendStr(b, "status", status)
		b = AppendStr(b, "call_id", it.callID)
		b = AppendStr(b, "name", it.name)
		b = AppendKey(b, false, "arguments")
		if done {
			b = jsonw.AppendQuotedBytes(b, it.args)
		} else {
			b = append(b, `""`...)
		}
	}
	return append(b, '}')
}

// reasoningSig 是思考项的 encrypted_content（JSON 字符串原文）：Ext[responses] 的原样写，别家的打成 rs1. 包。没有时返回 nil。
func (e *replyEncoder) reasoningSig(x ir.Ext) []byte {
	if enc := NonEmptyString(x[llm.FormatResponses].Known["encrypted_content"]); enc != nil {
		return enc
	}
	if s := e.signature(x, "", ""); s != "" {
		return jsonString(s)
	}
	return nil
}

// signature 把别家（不是 responses）的签名打成 rs1. 包。dir、kind 只给只有签名的项用。
// 别家格式超过一种时只打包名字排第一的，其余计入改写次数（同 codec/claude）。
func (e *replyEncoder) signature(x ir.Ext, dir, kind string) string {
	var fms []string
	for fm, d := range x {
		if fm != llm.FormatResponses && len(d.Known) > 0 {
			fms = append(fms, string(fm))
		}
	}
	if len(fms) == 0 {
		return ""
	}
	sort.Strings(fms)
	if len(fms) > 1 {
		e.rewrites["signature.extra_format"] += len(fms) - 1
	}
	d := x[llm.Format(fms[0])]
	s, err := ir.PackSig(llm.Format(fms[0]), ir.SigPack{Ext: d.Known, Model: d.Model, Dir: dir, Kind: kind})
	if err != nil {
		e.rewrites["signature.pack_failed"]++
		return ""
	}
	return s
}

// finish 收到 message_stop：结束开着的项，写结束事件。
func (e *replyEncoder) finish() {
	if e.ended || e.failed {
		return
	}
	e.start()
	e.closeItem()
	e.ended = true
	status, reason := e.terminal()
	name := "response.completed"
	if status == "incomplete" {
		name = "response.incomplete"
	}
	b := e.eventHead(name)
	b = append(b, `,"response":`...)
	b = e.appendResponse(b, status, reason)
	e.emit(name, append(b, '}'))
}

// terminal 按停止原因定结束状态：max_tokens 是 incomplete（max_output_tokens），refusal 是 incomplete（content_filter），
// 别的是 completed（和 DecodeStream 的 stopReason 反过来）。
func (e *replyEncoder) terminal() (status, reason string) {
	switch e.stop {
	case ir.StopMaxTokens:
		return "incomplete", "max_output_tokens"
	case ir.StopRefusal:
		return "incomplete", "content_filter"
	case ir.StopEndTurn, ir.StopToolUse, ir.StopSequence, ir.StopPauseTurn, "":
		return "completed", ""
	}
	e.rewrites["stop."+string(e.stop)]++
	return "completed", ""
}

// appendResponse 写 response 对象。status 是 in_progress 时 output 为空、没有 usage。
func (e *replyEncoder) appendResponse(b []byte, status, reason string) []byte {
	b = append(b, `{"id":`...)
	b = jsonw.AppendQuoted(b, e.id)
	b = append(b, `,"object":"response","created_at":`...)
	b = strconv.AppendInt(b, e.created, 10)
	b = AppendStr(b, "model", e.model)
	b = AppendStr(b, "status", status)
	if reason != "" {
		b = append(b, `,"incomplete_details":{"reason":`...)
		b = jsonw.AppendQuoted(b, reason)
		b = append(b, '}')
	}
	b = append(b, `,"output":[`...)
	if status != "in_progress" {
		for i, it := range e.items {
			if i > 0 {
				b = append(b, ',')
			}
			b = append(b, it...)
		}
	}
	b = append(b, ']')
	if status != "in_progress" {
		b = append(b, `,"usage":`...)
		b = appendUsage(b, e.usage)
	}
	return append(b, '}')
}

// appendUsage 写 responses 的用量。input_tokens 含缓存读写（中间格式的 Input 不含，照 sub2api 加回去）。nil 写全 0。
func appendUsage(b []byte, u *ir.Usage) []byte {
	if u == nil {
		u = &ir.Usage{}
	}
	in := u.Input + u.CacheRead + u.CacheWrite
	b = append(b, `{"input_tokens":`...)
	b = strconv.AppendInt(b, int64(in), 10)
	b = append(b, `,"input_tokens_details":{"cached_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheRead), 10)
	b = append(b, `},"output_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Output), 10)
	b = append(b, `,"output_tokens_details":{"reasoning_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Reasoning), 10)
	b = append(b, `},"total_tokens":`...)
	b = strconv.AppendInt(b, int64(in+u.Output), 10)
	return append(b, '}')
}

// emit 写一个流事件：内容到之前先攒着；输出项开始（output_item.added）算内容到了。非流式时不写事件。
func (e *replyEncoder) emit(name string, data []byte) {
	if !e.stream {
		return
	}
	ev := &sse.Event{Name: name, Data: jsonv.ParseBodyTrusted(data)} // data 是自己拼的
	if !e.wrote && name != "response.output_item.added" {
		e.pending = append(e.pending, ev)
		return
	}
	e.head(200, "text/event-stream; charset=utf-8")
	for _, p := range e.pending {
		e.out.Event(p)
	}
	e.pending = nil
	e.wrote = true
	e.out.Event(ev)
}

func (e *replyEncoder) head(status int, ctype string) {
	if e.headDone {
		return
	}
	e.headDone = true
	h := convert.Header{{Name: "Content-Type", Value: ctype}}
	if strings.HasPrefix(ctype, "text/event-stream") {
		h = append(convert.Header{{Name: "Cache-Control", Value: "no-cache"}}, h...)
	}
	e.out.Head(status, h)
}

func (e *replyEncoder) WroteContent() bool { return e.stream && e.wrote }

// Reset 换号重试前调用。流式已经写出内容时不能重来，什么都不做。
func (e *replyEncoder) Reset() {
	if e.wrote || e.headDone {
		return
	}
	*e = replyEncoder{out: e.out, stream: e.stream, rewrites: e.rewrites}
}

// Fail 回 OpenAI 格式的错误体。已经写出内容的，改成在流里写 response.failed。
func (e *replyEncoder) Fail(x ir.ErrorInfo) {
	if e.headDone {
		e.StreamError(x)
		return
	}
	e.pending = nil
	e.head(errorStatus(x), "application/json")
	e.out.Event(&sse.Event{Data: jsonv.ParseBodyTrusted(ErrorBody(x))})
	e.closed = true
}

// StreamError 在流里写 response.failed，response.output 带已经结束的输出项。还没写出任何东西时改走 Fail（带状态码）。
func (e *replyEncoder) StreamError(x ir.ErrorInfo) {
	if !e.headDone {
		e.Fail(x)
		return
	}
	if !e.stream || e.failed || e.ended {
		return
	}
	e.failed = true
	b := e.eventHead("response.failed")
	if x.Code != "" {
		// 上下文超限这类带具体 code 的已提交失败：精简错误事件，不带之前的输出项和用量。
		b = append(b, `,"response":{"id":"","object":"response","created_at":0,"status":"failed","output":[],"error":`...)
		b = appendFailedError(b, x)
		e.out.Event(&sse.Event{Name: "response.failed", Data: jsonv.ParseBodyTrusted(append(b, "}}"...))})
		e.closed = true
		return
	}
	b = append(b, `,"response":`...)
	b = e.appendResponse(b, "failed", "")
	b = b[:len(b)-1] // 去掉 response 对象的 }，补 error
	b = append(b, `,"error":`...)
	b = appendFailedError(b, x)
	e.out.Event(&sse.Event{Name: "response.failed", Data: jsonv.ParseBodyTrusted(append(b, "}}"...))})
	e.closed = true
}

func (e *replyEncoder) Rewrites() map[string]int { return e.rewrites }

// Close 非流式：写出整个 response 对象；流式：把还攒着的事件写出（没有内容的回复）。
func (e *replyEncoder) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	if e.stream {
		if len(e.pending) > 0 {
			e.head(200, "text/event-stream; charset=utf-8")
			for _, p := range e.pending {
				e.out.Event(p)
			}
			e.pending = nil
		}
		return nil
	}
	e.start()
	e.closeItem()
	status, reason := e.terminal()
	b := e.appendResponse(make([]byte, 0, 512), status, reason)
	e.head(200, "application/json")
	e.out.Event(&sse.Event{Data: jsonv.ParseBodyTrusted(b)})
	return nil
}
