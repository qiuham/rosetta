package chat

import (
	"strconv"
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// encodeReply：中间格式事件 → chat 的流（chat.completion.chunk）或整个回复（chat.completion）。
// 块的写法照 OpenAI 文档的流式例子，做法照 CPA claude_openai_response.go：
//
//	message_start       → 第一块 delta {"role":"assistant","content":""}
//	文字块的增量         → delta {"content":…}
//	思考块的增量         → delta {"reasoning_content":…}（DeepSeek、Kimi 的写法；OpenAI 自己不回推理文字）
//	工具调用块开始       → delta {"tool_calls":[{"index":i,"id","type":"function","function":{"name","arguments":""}}]}
//	工具调用的参数增量   → delta {"tool_calls":[{"index":i,"function":{"arguments":…}}]}
//	message_stop        → delta {} 带 finish_reason；客户端写了 stream_options.include_usage 时再写一块
//	                      {"choices":[],"usage":{…}}；最后 data: [DONE]
//
// 和 CPA 不同的一处：工具调用一开始就写（OpenAI 的写法），不攒到块结束。
// 签名（别家的 signature、encrypted_content）chat 没有地方放，丢掉，计入改写次数；别的块种类（opaque 等）不写，也计入。
// 流式：第一个内容增量到之前，开头的块先攒着（换号重试时丢掉，Fail 还能改状态码）。非流式：Close 时写出整个回复。
func (Codec) encodeReply(out sink, stream, usage bool) *replyEncoder {
	return &replyEncoder{out: out, stream: stream, usageChunk: usage, rewrites: map[string]int{}}
}

// replyEncoder 把中间格式事件写成 chat 格式。一个请求一个。
type replyEncoder struct {
	out        sink
	stream     bool
	usageChunk bool // 流尾写用量块

	headDone bool
	wrote    bool         // 流式：写过内容
	pending  []*sse.Event // 流式：内容到之前攒下的块
	closed   bool
	started  bool
	ended    bool

	id      string // 以 chatcmpl- 开头
	model   string
	created int64
	usage   *ir.Usage
	stop    ir.StopReason

	cur      ir.BlockKind // 开着的块；skip 时不写
	skip     bool
	toolIdx  int     // 开着的工具调用在 tool_calls 里的序号
	text     []byte  // 非流式：文字，已转义，不带引号
	thinking []byte  // 非流式：思考文字，已转义
	calls    []tcall // 非流式：工具调用

	rewrites map[string]int
}

// tcall 是非流式回复里的一个工具调用。
type tcall struct {
	id, name string
	args     []byte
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
		e.cur, e.skip = "", false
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

// setMessage 记下回复编号、模型、创建时刻。编号不以 chatcmpl- 开头的加上。例子：msg_1 → chatcmpl-msg_1。
func (e *replyEncoder) setMessage(m *ir.MessageInfo) {
	if m.ID != "" {
		e.id = m.ID
		if !strings.HasPrefix(e.id, "chatcmpl-") {
			e.id = "chatcmpl-" + e.id
		}
	}
	if m.Model != "" {
		e.model = m.Model
	}
	if m.Created != 0 {
		e.created = m.Created
	}
}

// start 写第一块（角色）。没收到 MessageStart 就先来了块时，也补一个。
func (e *replyEncoder) start() {
	if e.started {
		return
	}
	e.started = true
	if e.id == "" {
		e.id = "chatcmpl-"
	}
	b := e.chunkHead()
	b = append(b, `{"role":"assistant","content":""}`...)
	e.emit(e.chunkTail(b, ""), false)
}

// chunkHead 写一块的开头，到 "delta": 为止。
func (e *replyEncoder) chunkHead() []byte {
	b := make([]byte, 0, 256)
	b = append(b, `{"id":`...)
	b = jsonw.AppendQuoted(b, e.id)
	b = append(b, `,"object":"chat.completion.chunk","created":`...)
	b = strconv.AppendInt(b, e.created, 10)
	b = jsonw.AppendStr(b, "model", e.model)
	return append(b, `,"choices":[{"index":0,"delta":`...)
}

// chunkTail 写一块的结尾：finish_reason（空串写 null）。
func (e *replyEncoder) chunkTail(b []byte, finish string) []byte {
	b = append(b, `,"logprobs":null,"finish_reason":`...)
	if finish == "" {
		b = append(b, "null"...)
	} else {
		b = jsonw.AppendQuoted(b, finish)
	}
	return append(b, "}]}"...)
}

func (e *replyEncoder) blockStart(blk *ir.Block) {
	e.start()
	e.cur, e.skip = ir.KindText, false
	if blk != nil {
		e.cur = blk.Kind
		if len(blk.Ext) > 0 {
			e.rewrites["signature.dropped"]++
		}
	}
	switch e.cur {
	case ir.KindText, ir.KindThinking:
	case ir.KindToolUse:
		var id, name string
		if blk.ToolUse != nil {
			id, name = blk.ToolUse.ID, blk.ToolUse.Name
		}
		e.toolIdx = len(e.calls)
		e.calls = append(e.calls, tcall{id: id, name: name})
		if !e.stream {
			return
		}
		b := e.chunkHead()
		b = append(b, `{"tool_calls":[{"index":`...)
		b = strconv.AppendInt(b, int64(e.toolIdx), 10)
		b = jsonw.AppendStr(b, "id", id)
		b = append(b, `,"type":"function","function":{"name":`...)
		b = jsonw.AppendQuoted(b, name)
		b = append(b, `,"arguments":""}}]}`...)
		e.emit(e.chunkTail(b, ""), true)
	default:
		e.skip = true
		e.rewrites["block."+string(e.cur)]++
	}
}

func (e *replyEncoder) blockDelta(d ir.Delta) {
	if e.skip || e.cur == "" {
		return
	}
	if len(d.Ext) > 0 {
		e.rewrites["signature.dropped"]++
	}
	var key, s string
	switch {
	case d.Text != "" && e.cur == ir.KindText:
		key, s = "content", d.Text
		if !e.stream {
			e.text = jsonw.AppendEscaped(e.text, s)
		}
	case d.Thinking != "" && e.cur == ir.KindThinking:
		key, s = "reasoning_content", d.Thinking
		if !e.stream {
			e.thinking = jsonw.AppendEscaped(e.thinking, s)
		}
	case d.ArgsJSON != "" && e.cur == ir.KindToolUse:
		if !e.stream {
			c := &e.calls[e.toolIdx]
			c.args = append(c.args, d.ArgsJSON...)
			return
		}
		b := e.chunkHead()
		b = append(b, `{"tool_calls":[{"index":`...)
		b = strconv.AppendInt(b, int64(e.toolIdx), 10)
		b = append(b, `,"function":{"arguments":`...)
		b = jsonw.AppendQuoted(b, d.ArgsJSON)
		b = append(b, "}}]}"...)
		e.emit(e.chunkTail(b, ""), true)
		return
	default:
		return
	}
	if !e.stream {
		return
	}
	b := e.chunkHead()
	b = append(b, `{"`...)
	b = append(b, key...)
	b = append(b, `":`...)
	b = jsonw.AppendQuoted(b, s)
	e.emit(e.chunkTail(append(b, '}'), ""), true)
}

// finishReason 是这次回复的 finish_reason。
func (e *replyEncoder) finishReason() string {
	fr, ok := finishReason(e.stop)
	if !ok {
		e.rewrites["stop."+string(e.stop)]++
	}
	return fr
}

// finish 收到 message_stop：流式写结束块、用量块、[DONE]；非流式只记下，Close 时写。
func (e *replyEncoder) finish() {
	if e.ended || e.closed {
		return
	}
	e.start()
	e.ended = true
	if !e.stream {
		return
	}
	b := e.chunkHead()
	e.emit(e.chunkTail(append(b, "{}"...), e.finishReason()), false)
	if e.usageChunk {
		b = make([]byte, 0, 256)
		b = append(b, `{"id":`...)
		b = jsonw.AppendQuoted(b, e.id)
		b = append(b, `,"object":"chat.completion.chunk","created":`...)
		b = strconv.AppendInt(b, e.created, 10)
		b = jsonw.AppendStr(b, "model", e.model)
		b = append(b, `,"choices":[],"usage":`...)
		b = appendUsage(b, e.usage)
		e.emit(append(b, '}'), false)
	}
	e.emitEvent(&sse.Event{Data: jsonv.Body{Raw: doneData}}, false)
}

// doneData 是流的最后一块 data: [DONE]。
var doneData = []byte("[DONE]")

// emit 写一块：内容到之前先攒着；content 为真的块（文字、思考、工具调用）算内容到了。非流式时不写。
func (e *replyEncoder) emit(data []byte, content bool) {
	e.emitEvent(&sse.Event{Data: jsonv.ParseBodyTrusted(data)}, content) // data 是自己拼的
}

func (e *replyEncoder) emitEvent(ev *sse.Event, content bool) {
	if !e.stream {
		return
	}
	if !e.wrote && !content {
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

// Fail 回 OpenAI 格式的错误体。已经写出内容的，改成在流里写一块错误。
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

// StreamError 在流里写一块 {"error":{…}}，不写 [DONE]。还没写出任何东西时改走 Fail（带状态码）。
func (e *replyEncoder) StreamError(x ir.ErrorInfo) {
	if !e.headDone {
		e.Fail(x)
		return
	}
	if !e.stream || e.closed {
		return
	}
	e.out.Event(errorEvent(x))
	e.closed = true
}

func (e *replyEncoder) Rewrites() map[string]int { return e.rewrites }

// Close 非流式：写出整个回复；流式：把还攒着的块写出（没有内容的回复）。
func (e *replyEncoder) Close() {
	if e.closed {
		return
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
		return
	}
	e.start()
	e.head(200, "application/json")
	e.out.Event(&sse.Event{Data: jsonv.ParseBodyTrusted(e.appendCompletion(make([]byte, 0, 512+len(e.text)+len(e.thinking))))})
}

// appendCompletion 写非流式的整个回复（chat.completion）。没有文字时 content 写 null（OpenAI 有工具调用时这样写）。
func (e *replyEncoder) appendCompletion(b []byte) []byte {
	b = append(b, `{"id":`...)
	b = jsonw.AppendQuoted(b, e.id)
	b = append(b, `,"object":"chat.completion","created":`...)
	b = strconv.AppendInt(b, e.created, 10)
	b = jsonw.AppendStr(b, "model", e.model)
	b = append(b, `,"choices":[{"index":0,"message":{"role":"assistant","content":`...)
	if len(e.text) == 0 {
		b = append(b, "null"...)
	} else {
		b = append(b, '"')
		b = append(b, e.text...)
		b = append(b, '"')
	}
	if len(e.thinking) > 0 {
		b = append(b, `,"reasoning_content":"`...)
		b = append(b, e.thinking...)
		b = append(b, '"')
	}
	if len(e.calls) > 0 {
		b = append(b, `,"tool_calls":[`...)
		for i, c := range e.calls {
			if i > 0 {
				b = append(b, ',')
			}
			args := c.args
			if len(args) == 0 {
				args = []byte("{}")
			}
			b = append(b, `{"id":`...)
			b = jsonw.AppendQuoted(b, c.id)
			b = append(b, `,"type":"function","function":{"name":`...)
			b = jsonw.AppendQuoted(b, c.name)
			b = append(b, `,"arguments":`...)
			b = jsonw.AppendQuotedBytes(b, args)
			b = append(b, "}}"...)
		}
		b = append(b, ']')
	}
	b = append(b, `},"logprobs":null,"finish_reason":`...)
	b = jsonw.AppendQuoted(b, e.finishReason())
	b = append(b, `}],"usage":`...)
	b = appendUsage(b, e.usage)
	return append(b, '}')
}
