package claude

import (
	"bytes"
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

// encodeStream 新建一个写回复的编码器。
//
// 流式：第一个内容块开始以前，事件先攒着（Reset 丢掉，Fail 还能改状态码）；内容块一到，写回复头和攒下的事件。
// 非流式：全部攒着，Close 时拼成一条 Messages 回复写出。
func (Codec) encodeStream(out sink, stream bool) *encoder {
	return &encoder{out: out, stream: stream, rewrites: map[string]int{}}
}

// encoder 把中间格式事件写成 claude 格式。一个请求一个。
// 每个事件的数据直接拼字节（docs/host.md 17.7），不建中间对象。
type encoder struct {
	out    sink
	stream bool

	headDone bool         // 回复头写了
	wrote    bool         // 流式：写过内容块
	pending  []*sse.Event // 流式：内容块到之前攒下的事件

	started  bool // message_start 发过
	msgID    string
	model    string
	next     int        // 下一个客户端块序号
	cur      *openBlock // 当前开着的块
	usage    *ir.Usage  // 最后一次的用量
	stop     ir.StopReason
	stopSeq  string
	content  []byte // 非流式：拼好的块，逗号分隔，不带方括号
	rewrites map[string]int
	closed   bool
}

// openBlock 是开着的一个块。
type openBlock struct {
	kind   ir.BlockKind
	index  int  // 客户端块序号
	skip   bool // 客户端格式表示不了，整块不写
	id     string
	name   string
	ext    ir.Ext
	text   []byte // 非流式：文字、思考文字，已转义，不带引号
	args   []byte // 非流式：工具参数原文
	commen bool   // 文字块是 codex 的中间解说
}

func (e *encoder) Write(evs ...ir.Event) {
	for i := range evs {
		e.one(&evs[i])
	}
}

// 不带变量的几个事件。数据当不可变用，几个事件共享没问题。
var (
	pingData        = []byte(`{"type":"ping"}`)
	messageStopData = []byte(`{"type":"message_stop"}`)
)

func (e *encoder) one(ev *ir.Event) {
	if ev.Usage != nil {
		u := *ev.Usage
		e.usage = &u
	}
	switch ev.Kind {
	case ir.EvMessageStart:
		if ev.Message != nil {
			e.msgID, e.model = ev.Message.ID, ev.Message.Model
		}
		e.start()
	case ir.EvBlockStart:
		e.blockStart(ev)
	case ir.EvBlockDelta:
		e.blockDelta(ev)
	case ir.EvBlockStop:
		e.blockStop()
	case ir.EvMessageDelta, ir.EvMessageStop:
		e.messageEnd(ev)
	case ir.EvError:
		if ev.Err != nil {
			e.StreamError(*ev.Err)
		}
	case ir.EvPing:
		if e.stream && e.wrote {
			e.emit("ping", pingData)
		}
	case ir.EvRaw:
		// 本步入口和上游格式不同，只带原事件的事件跳过（docs/host.md 4.2 第 3 条）。
	}
}

// messageEnd 处理 message_delta 和 message_stop。
func (e *encoder) messageEnd(ev *ir.Event) {
	e.blockStop()
	if ev.Kind == ir.EvMessageDelta {
		e.stop, e.stopSeq = ev.Stop, ev.StopSeq
	}
	if !e.stream {
		return
	}
	if ev.Kind == ir.EvMessageStop {
		e.emit("message_stop", messageStopData)
		return
	}
	b := append(make([]byte, 0, 256), `{"type":"message_delta","delta":{"stop_reason":`...)
	b = jsonw.AppendQuoted(b, e.stopReason())
	b = append(b, `,"stop_sequence":`...)
	b = e.appendStopSeq(b)
	b = append(b, `},"usage":`...)
	b = appendUsage(b, e.usage)
	e.emit("message_delta", append(b, '}'))
}

// start 发 message_start。没收到 MessageStart 就先来了块时，也补一个。
func (e *encoder) start() {
	if e.started {
		return
	}
	e.started = true
	if !e.stream {
		return
	}
	b := append(make([]byte, 0, 384), `{"type":"message_start","message":`...)
	b = e.appendMessage(b, nil)
	e.emit("message_start", append(b, '}'))
}

// appendMessage 写 message 对象。content 为 nil 时是流式的开头：内容空、停止原因 null。
func (e *encoder) appendMessage(b, content []byte) []byte {
	b = append(b, `{"id":`...)
	b = jsonw.AppendQuoted(b, e.messageID())
	b = append(b, `,"type":"message","role":"assistant","model":`...)
	b = jsonw.AppendQuoted(b, e.model)
	b = append(b, `,"content":[`...)
	b = append(b, content...)
	b = append(b, `],"stop_reason":`...)
	if content == nil {
		b = append(b, `null,"stop_sequence":null`...)
	} else {
		b = jsonw.AppendQuoted(b, e.stopReason())
		b = append(b, `,"stop_sequence":`...)
		b = e.appendStopSeq(b)
	}
	b = append(b, `,"usage":`...)
	b = appendUsage(b, e.usage)
	return append(b, '}')
}

// messageID 按 claude 的写法给消息编号：不以 msg_ 开头的加上 msg_。例子：resp_abc → msg_resp_abc。
func (e *encoder) messageID() string {
	if strings.HasPrefix(e.msgID, "msg_") {
		return e.msgID
	}
	return "msg_" + e.msgID
}

func (e *encoder) blockStart(ev *ir.Event) {
	e.blockStop()
	e.start()
	b := &openBlock{kind: ir.KindText}
	if ev.Block != nil {
		b.kind, b.ext = ev.Block.Kind, ev.Block.Ext.Clone()
		if ev.Block.ToolUse != nil {
			b.id, b.name = ev.Block.ToolUse.ID, ev.Block.ToolUse.Name
		}
		b.commen = ev.Block.Phase != ""
	}
	e.cur = b
	switch b.kind {
	case ir.KindText:
		if b.commen {
			e.rewrites["text.phase"]++
		}
	case ir.KindThinking, ir.KindToolUse:
	default:
		b.skip = true
		e.rewrites["block."+string(b.kind)]++
		return
	}
	b.index = e.next
	e.next++
	if e.stream {
		e.emitBlockStart(b)
	}
}

// emitBlockStart 写 content_block_start。
func (e *encoder) emitBlockStart(b *openBlock) {
	d := e.eventHead(make([]byte, 0, 128+len(b.id)+len(b.name)), "content_block_start", b.index)
	d = append(d, `,"content_block":`...)
	switch b.kind {
	case ir.KindThinking:
		d = append(d, `{"type":"thinking","thinking":"","signature":""}`...)
	case ir.KindToolUse:
		d = append(d, `{"type":"tool_use","id":`...)
		d = jsonw.AppendQuoted(d, b.id)
		d = append(d, `,"name":`...)
		d = jsonw.AppendQuoted(d, b.name)
		d = append(d, `,"input":{}}`...)
	default:
		d = append(d, `{"type":"text","text":""}`...)
	}
	e.emit("content_block_start", append(d, '}'))
}

// eventHead 写 {"type":<名字>,"index":<序号>，不收尾。
func (e *encoder) eventHead(d []byte, name string, index int) []byte {
	d = append(d, `{"type":"`...)
	d = append(d, name...)
	d = append(d, `","index":`...)
	return strconv.AppendInt(d, int64(index), 10)
}

func (e *encoder) blockDelta(ev *ir.Event) {
	b := e.cur
	if b == nil || b.skip {
		return
	}
	d := ev.Delta
	if len(d.Ext) > 0 {
		b.ext = mergeExt(b.ext, d.Ext.Clone())
	}
	switch {
	case d.Text != "" && b.kind == ir.KindText:
		e.delta(b, "text_delta", "text", d.Text)
	case d.Thinking != "" && b.kind == ir.KindThinking:
		e.delta(b, "thinking_delta", "thinking", d.Thinking)
	case d.ArgsJSON != "" && b.kind == ir.KindToolUse:
		if !e.stream {
			b.args = append(b.args, d.ArgsJSON...)
			return
		}
		e.delta(b, "input_json_delta", "partial_json", d.ArgsJSON)
	}
}

// delta 写一个 content_block_delta：{"type":"content_block_delta","index":N,"delta":{"type":<typ>,<key>:<s>}}。
// 非流式时把文字攒进块里。
func (e *encoder) delta(b *openBlock, typ, key, s string) {
	if !e.stream {
		if key != "signature" {
			b.text = jsonw.AppendEscaped(b.text, s)
		}
		return
	}
	d := e.eventHead(make([]byte, 0, 96+len(s)+len(s)/8), "content_block_delta", b.index)
	d = append(d, `,"delta":{"type":"`...)
	d = append(d, typ...)
	d = append(d, `","`...)
	d = append(d, key...)
	d = append(d, `":`...)
	d = jsonw.AppendQuoted(d, s)
	e.emit("content_block_delta", append(d, '}', '}'))
}

// blockStop 结束当前块。思考块先写签名；别的块带着别家签名时，后面补一个只有签名的思考块（dir=prev）。
func (e *encoder) blockStop() {
	b := e.cur
	if b == nil {
		return
	}
	e.cur = nil
	if b.skip {
		return
	}
	var sig, tail string
	if b.kind == ir.KindThinking {
		sig = e.signature(b.ext, "", "")
	} else {
		tail = e.signature(b.ext, "prev", string(b.kind))
	}
	if sig != "" {
		e.delta(b, "signature_delta", "signature", sig)
	}
	if e.stream {
		e.emitBlockStop(b.index)
	} else {
		e.addContent(b, sig)
	}
	if tail != "" {
		e.sigOnly(tail)
	}
}

func (e *encoder) emitBlockStop(index int) {
	d := e.eventHead(make([]byte, 0, 48), "content_block_stop", index)
	e.emit("content_block_stop", append(d, '}'))
}

// sigOnly 写一个只有签名的思考块。
func (e *encoder) sigOnly(sig string) {
	b := &openBlock{kind: ir.KindThinking, index: e.next}
	e.next++
	if !e.stream {
		e.addContent(b, sig)
		return
	}
	e.emitBlockStart(b)
	e.delta(b, "signature_delta", "signature", sig)
	e.emitBlockStop(b.index)
}

// addContent 把非流式回复里的一个块拼进 e.content。
func (e *encoder) addContent(b *openBlock, sig string) {
	c := e.content
	if len(c) > 0 {
		c = append(c, ',')
	}
	c = appendFinal(c, b, sig)
	e.content = c
}

// appendFinal 写非流式回复里的一个块。
func appendFinal(c []byte, b *openBlock, sig string) []byte {
	switch b.kind {
	case ir.KindThinking:
		c = append(c, `{"type":"thinking","thinking":"`...)
		c = append(c, b.text...)
		c = append(c, `","signature":`...)
		c = jsonw.AppendQuoted(c, sig)
	case ir.KindToolUse:
		c = append(c, `{"type":"tool_use","id":`...)
		c = jsonw.AppendQuoted(c, b.id)
		c = append(c, `,"name":`...)
		c = jsonw.AppendQuoted(c, b.name)
		c = append(c, `,"input":`...)
		if len(bytes.TrimSpace(b.args)) == 0 || !json.Valid(b.args) {
			c = append(c, '{', '}')
		} else {
			c = append(c, b.args...)
		}
	default:
		c = append(c, `{"type":"text","text":"`...)
		c = append(c, b.text...)
		c = append(c, '"')
	}
	return append(c, '}')
}

// signature 算一个块写给客户端的签名：
//   - Ext[claude].Known["signature"]：原样写（同格式）。
//   - 别家的 Known：ir.PackSig 打包。dir、kind 只给只有签名的块用。
//
// 别家格式超过一种时只打包名字排第一的，其余计入改写次数。
func (e *encoder) signature(x ir.Ext, dir, kind string) string {
	if len(x) == 0 {
		return ""
	}
	if dir == "" {
		if v, ok := x[llm.FormatClaude].Known["signature"]; ok {
			var s string
			if json.Unmarshal(v, &s) == nil {
				return s
			}
		}
	}
	var fms []string
	for fm, d := range x {
		if fm != llm.FormatClaude && len(d.Known) > 0 {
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

// stopReason 把中间格式的停止原因写成 claude 的（设计稿 9.4 对照表）。
func (e *encoder) stopReason() string {
	switch e.stop {
	case ir.StopEndTurn, ir.StopToolUse, ir.StopMaxTokens, ir.StopSequence, ir.StopPauseTurn, ir.StopRefusal:
		return string(e.stop)
	case ir.StopContextExceeded:
		return "model_context_window_exceeded"
	default:
		if e.stop == "" {
			e.rewrites["stop.empty"]++
		} else {
			e.rewrites["stop."+string(e.stop)]++
		}
		return string(ir.StopEndTurn)
	}
}

func (e *encoder) appendStopSeq(b []byte) []byte {
	if e.stop == ir.StopSequence && e.stopSeq != "" {
		return jsonw.AppendQuoted(b, e.stopSeq)
	}
	return append(b, "null"...)
}

// appendUsage 写 claude 的用量。nil 写全 0。
func appendUsage(b []byte, u *ir.Usage) []byte {
	if u == nil {
		u = &ir.Usage{}
	}
	b = append(b, `{"input_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Input), 10)
	b = append(b, `,"cache_creation_input_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheWrite), 10)
	b = append(b, `,"cache_read_input_tokens":`...)
	b = strconv.AppendInt(b, int64(u.CacheRead), 10)
	b = append(b, `,"output_tokens":`...)
	b = strconv.AppendInt(b, int64(u.Output), 10)
	return append(b, '}')
}

// emit 写一个流事件：内容块开始以前先攒着。data 归事件所有。
func (e *encoder) emit(name string, data []byte) {
	ev := &sse.Event{Name: name, Data: jsonv.ParseBodyTrusted(data)} // data 是自己拼的
	if !e.wrote && name != "content_block_start" {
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

func (e *encoder) head(status int, ctype string) {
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

func (e *encoder) WroteContent() bool { return e.stream && e.wrote }

// Reset 换号重试前调用。流式已经写出内容时不能重来，什么都不做。
func (e *encoder) Reset() {
	if e.wrote || e.headDone {
		return
	}
	*e = encoder{out: e.out, stream: e.stream, rewrites: e.rewrites}
}

// Fail 回 claude 错误体。已经写出内容的，改成在流里写错误事件。
func (e *encoder) Fail(x ir.ErrorInfo) {
	if e.headDone {
		e.StreamError(x)
		return
	}
	e.pending = nil
	e.head(errorStatus(x), "application/json")
	e.out.Event(&sse.Event{Data: jsonv.ParseBody(ErrorBody(x))})
	e.closed = true
}

// StreamError 在流里写 claude 的 error 事件。还没写出任何东西时改走 Fail（带状态码）。
func (e *encoder) StreamError(x ir.ErrorInfo) {
	if !e.headDone {
		e.Fail(x)
		return
	}
	if !e.stream {
		return
	}
	ev := &sse.Event{Name: "error", Data: jsonv.ParseBody(ErrorBody(x))}
	e.out.Event(ev)
	e.closed = true
}

func (e *encoder) Rewrites() map[string]int { return e.rewrites }

// Close 非流式：拼回复写出；流式：把还攒着的事件写出（没有内容块的回复）。
func (e *encoder) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	e.blockStop()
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
	content := e.content
	if content == nil {
		content = []byte{}
	}
	msg := e.appendMessage(make([]byte, 0, 256+len(content)), content)
	e.head(200, "application/json")
	e.out.Event(&sse.Event{Data: jsonv.ParseBodyTrusted(msg)})
	return nil
}
