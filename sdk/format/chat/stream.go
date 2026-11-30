package chat

import (
	"bytes"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// 上游方向：chat 的流（chat.completion.chunk）或整个回复（chat.completion）→ 中间格式事件。
//
//	第一块                               → message_start（id、model、created）
//	delta.reasoning_content / reasoning  → 思考块（DeepSeek、Kimi 的写法）
//	delta.content                        → 文字块
//	delta.tool_calls[i]                  → 工具调用块：带 id 或新的 index 开一个块，arguments 是参数增量；工具名按 r.ToolNames 换回原名
//	finish_reason                        → 关掉开着的块，记下停止原因
//	usage（include_usage 时在最后一块，choices 为空） → 用量
//	data: [DONE]                         → message_delta（停止原因、用量）、message_stop
//	{"error":{…}}                        → 不产出中间格式事件，只记下失败（Failure）
//
// 同一时刻只开一个块：思考、文字、工具调用来回切换时先关上一个块。几个工具调用的参数交错到达时（OpenAI 文档没说会这样），
// 已经关掉的那个调用后来的参数片段丢掉（推断不会出现）。
// 结束：见过 [DONE] 算完整；没有 [DONE]、但见过 finish_reason 的，流读完时也算完整（有的兼容接口不发 [DONE]，推断）。
type decoder struct {
	names map[string]string // 上游工具名 → 客户端原名

	started bool
	next    int          // 下一个块的序号
	open    ir.BlockKind // 开着的块；空串是没有
	tool    int          // 开着的工具调用块对应的 tool_calls index
	tools   int          // 开过几个工具调用块
	stop    string       // finish_reason
	stopped bool         // 见过 finish_reason
	done    bool         // 写过 message_stop
	usage   *ir.Usage
	failure *ir.Failure

	out []ir.Event
}

func newDecoder(r *ir.Request) *decoder {
	return &decoder{names: r.ToolNames, tool: -1}
}

// Feed 收一块。返回这一块产出的中间格式事件；什么都没产出时返回一个只带原事件的事件（EvRaw）。
func (d *decoder) Feed(ev *sse.Event) []ir.Event {
	d.out = nil
	n := ev.Data.JSON
	switch {
	case n == nil:
		if bytes.Equal(bytes.TrimSpace(ev.Data.Raw), doneData) {
			d.end()
		}
	case n.Kind() != jsonv.KindObject:
	case n.Get("error") != nil && n.Get("error").Kind() != jsonv.KindNull:
		d.failure = &ir.Failure{Status: parseError(0, rawOf(n)).Status, Body: rawOf(n)}
	case jsonv.StrField(n, "object") == "chat.completion":
		d.whole(n)
	default:
		d.chunk(n)
	}
	out := d.out
	d.out = nil
	if len(out) == 0 {
		return []ir.Event{{Kind: ir.EvRaw, Raw: ev}}
	}
	out[len(out)-1].Raw = ev
	return out
}

// Finish 流读完：见过 finish_reason 还没结束的，补上结束事件。返回补的事件和流完不完整。
func (d *decoder) Finish() ([]ir.Event, bool) {
	d.out = nil
	if d.stopped {
		d.end()
	}
	out := d.out
	d.out = nil
	return out, d.done
}

func (d *decoder) emit(e ir.Event) { d.out = append(d.out, e) }

func (d *decoder) begin(n *jsonv.Node) {
	if d.started {
		return
	}
	d.started = true
	m := &ir.MessageInfo{ID: jsonv.StrField(n, "id"), Model: jsonv.StrField(n, "model")}
	if c := n.Get("created"); c != nil && c.Kind() == jsonv.KindNumber {
		m.Created, _ = strconv.ParseInt(c.Num(), 10, 64)
	}
	d.emit(ir.Event{Kind: ir.EvMessageStart, Message: m})
}

// chunk 读一块 chat.completion.chunk。
func (d *decoder) chunk(n *jsonv.Node) {
	d.begin(n)
	if u := readUsage(n.Get("usage")); u != nil {
		d.usage = u
	}
	ch := n.Get("choices")
	if ch == nil || ch.Kind() != jsonv.KindArray || ch.Len() == 0 {
		return
	}
	c := ch.Index(0)
	if delta := c.Get("delta"); delta != nil && delta.Kind() == jsonv.KindObject {
		d.delta(delta)
	}
	if fr := c.Get("finish_reason"); fr != nil && fr.Kind() == jsonv.KindString {
		d.closeBlock()
		d.stop, d.stopped = fr.Str(), true
	}
}

// delta 读一块的 delta：思考、文字、工具调用，按这个顺序。
func (d *decoder) delta(n *jsonv.Node) {
	if t := reasoningOf(n); t != "" {
		d.openBlock(ir.KindThinking, nil)
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next - 1, Delta: ir.Delta{Thinking: t}})
	}
	if t := jsonv.StrField(n, "content"); t != "" {
		d.openBlock(ir.KindText, nil)
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next - 1, Delta: ir.Delta{Text: t}})
	}
	tc := n.Get("tool_calls")
	if tc == nil || tc.Kind() != jsonv.KindArray {
		return
	}
	for i := range tc.Len() {
		d.toolDelta(tc.Index(i), i)
	}
}

// reasoningOf 读思考文字：reasoning_content（DeepSeek、Kimi），没有时 reasoning（OpenRouter 等，推断）。
func reasoningOf(n *jsonv.Node) string {
	if t := jsonv.StrField(n, "reasoning_content"); t != "" {
		return t
	}
	return jsonv.StrField(n, "reasoning")
}

// toolDelta 读一个工具调用片段。index 没写时用它在数组里的位置。
func (d *decoder) toolDelta(c *jsonv.Node, pos int) {
	idx := pos
	if x, ok := intField(c, "index"); ok {
		idx = x
	}
	f := c.Get("function")
	if d.open != ir.KindToolUse || d.tool != idx {
		if idx < d.tools && d.tool != idx {
			return // 关掉的调用后来的片段，见 decoder 的说明
		}
		name := jsonv.StrField(f, "name")
		if orig, ok := d.names[name]; ok {
			name = orig
		}
		d.openBlock(ir.KindToolUse, &ir.ToolUse{ID: jsonv.StrField(c, "id"), Name: name})
		d.tool = idx
		d.tools = idx + 1
	}
	if a := jsonv.StrField(f, "arguments"); a != "" {
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next - 1, Delta: ir.Delta{ArgsJSON: a}})
	}
}

// openBlock 开一个块；同种的文字、思考块开着时接着用。
func (d *decoder) openBlock(kind ir.BlockKind, tu *ir.ToolUse) {
	if d.open == kind && kind != ir.KindToolUse {
		return
	}
	d.closeBlock()
	d.open = kind
	d.emit(ir.Event{Kind: ir.EvBlockStart, Index: d.next, Block: &ir.Block{Kind: kind, ToolUse: tu}})
	d.next++
}

func (d *decoder) closeBlock() {
	if d.open == "" {
		return
	}
	d.emit(ir.Event{Kind: ir.EvBlockStop, Index: d.next - 1})
	d.open, d.tool = "", -1
}

// end 写结束事件：停止原因、用量、message_stop。只写一次。
func (d *decoder) end() {
	if d.done || !d.started {
		return
	}
	d.closeBlock()
	d.done = true
	d.emit(ir.Event{Kind: ir.EvMessageDelta, Stop: stopReason(d.stop, d.tools > 0), Usage: d.usage})
	d.emit(ir.Event{Kind: ir.EvMessageStop})
}

// whole 读非流式的整个回复（chat.completion）：拆成和流式一样的事件。
func (d *decoder) whole(n *jsonv.Node) {
	d.begin(n)
	d.usage = readUsage(n.Get("usage"))
	ch := n.Get("choices")
	if ch != nil && ch.Kind() == jsonv.KindArray && ch.Len() > 0 {
		c := ch.Index(0)
		if m := c.Get("message"); m != nil && m.Kind() == jsonv.KindObject {
			d.delta(m)
		}
		d.closeBlock()
		d.stop, d.stopped = jsonv.StrField(c, "finish_reason"), true
	}
	d.end()
}
