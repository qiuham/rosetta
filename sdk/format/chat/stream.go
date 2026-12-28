package chat

import (
	"bytes"
	"sort"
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
//	delta.tool_calls[i]                  → 工具调用块：按 index（缺省时按 id；都没有时接到最近收到片段的调用）归到各自调用，arguments 是参数增量；工具名按 r.ToolNames 换回原名
//	finish_reason                        → 关掉开着的块，记下停止原因
//	usage（include_usage 时在最后一块，choices 为空） → 用量
//	data: [DONE]                         → message_delta（停止原因、用量）、message_stop
//	{"error":{…}}                        → 不产出中间格式事件，只记下失败（Failure）
//
// 同一时刻只开一个块：思考、文字、工具调用来回切换时先关上一个块。工具调用的参数片段先按 index 或 id 攒着，
// 等流结束（end）时按出现顺序补发成块；同一调用的后到片段不会因为中途穿插文字而丢失。
// 结束：见过 [DONE] 算完整；没有 [DONE]、但见过 finish_reason 的，流读完时也算完整（有的兼容接口不发 [DONE]，推断）。
type decoder struct {
	names map[string]string // 上游工具名 → 客户端原名

	started  bool
	next     int          // 下一个块的序号
	open     ir.BlockKind // 开着的块；空串是没有
	byIndex  map[int]*toolCall
	byID     map[string]*toolCall
	order    []*toolCall // 工具调用出现的先后
	last     *toolCall   // 最近收到片段的调用（没有 index/id 的片段接到它）
	seq      int         // 片段到达顺序，合并别名时保持参数顺序
	nextCall int         // 下一个调用的出现序号（只增不减）
	tools    int         // 出现的工具调用个数
	stop     string      // finish_reason
	stopped  bool        // 见过 finish_reason
	done     bool        // 写过 message_stop
	usage    *ir.Usage
	failure  *ir.Failure
	content  bool // 见过语义输出（正文、思考或工具调用片段）

	out []ir.Event
}

// toolCall 是一个工具调用在流里攒下的状态。
type toolCall struct {
	id      string
	name    string
	created int       // 出现顺序
	args    []toolArg // 参数增量，按到达顺序
	done    bool      // 已经补发成块
}

type toolArg struct {
	seq  int
	text string
}

func newDecoder(r *ir.Request) *decoder {
	return &decoder{names: r.ToolNames, byIndex: map[int]*toolCall{}, byID: map[string]*toolCall{}}
}

// Content 报告流里已经见过语义输出（正文、思考或工具调用片段）；工具调用可能还攒着没开块。
func (d *decoder) Content() bool { return d.content }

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
	if fr := c.Get("finish_reason"); fr != nil && fr.Kind() == jsonv.KindString && fr.Str() != "" {
		d.closeBlock()
		d.stop, d.stopped = fr.Str(), true
	}
}

// delta 读一块的 delta：思考、文字、工具调用，按这个顺序。
func (d *decoder) delta(n *jsonv.Node) {
	if t := reasoningOf(n); t != "" {
		d.content = true
		d.openBlock(ir.KindThinking, nil)
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next - 1, Delta: ir.Delta{Thinking: t}})
	}
	if t := jsonv.StrField(n, "content"); t != "" {
		d.content = true
		d.openBlock(ir.KindText, nil)
		d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next - 1, Delta: ir.Delta{Text: t}})
	}
	tc := n.Get("tool_calls")
	if tc == nil || tc.Kind() != jsonv.KindArray {
		return
	}
	for i := range tc.Len() {
		d.toolDelta(tc.Index(i))
	}
}

// reasoningOf 读思考文字：reasoning_content（DeepSeek、Kimi），没有时 reasoning（OpenRouter 等，推断）。
func reasoningOf(n *jsonv.Node) string {
	if t := jsonv.StrField(n, "reasoning_content"); t != "" {
		return t
	}
	return jsonv.StrField(n, "reasoning")
}

// toolDelta 读一个工具调用片段。有 index 按 index 认调用；没 index 时按 id 认；都没有就接到最近收到片段的调用上。
func (d *decoder) toolDelta(c *jsonv.Node) {
	f := c.Get("function")
	id := jsonv.StrField(c, "id")
	name := jsonv.StrField(f, "name")
	idx, hasIdx := intField(c, "index")
	args := jsonv.StrField(f, "arguments")
	if !hasIdx && id == "" && name == "" && args == "" {
		return
	}
	if id != "" || name != "" || args != "" { // 只有 index/type 的空片段不改 d.last，但也不算语义内容
		d.content = true
	}

	var tc *toolCall
	switch {
	case hasIdx && id != "":
		ic, dc := d.byIndex[idx], d.byID[id]
		switch {
		case ic != nil && dc != nil && ic != dc:
			tc = d.mergeToolCalls(ic, dc)
		case ic != nil:
			tc = ic
		case dc != nil:
			tc = dc
		}
	case hasIdx:
		tc = d.byIndex[idx]
	case id != "":
		tc = d.byID[id]
	default:
		tc = d.last
	}
	if tc == nil {
		tc = &toolCall{created: d.nextCall}
		d.nextCall++
		d.order = append(d.order, tc)
	}
	if hasIdx {
		d.byIndex[idx] = tc
	}
	if id != "" {
		if tc.id == "" {
			tc.id = id
		}
		d.byID[id] = tc
	}
	if tc.name == "" && name != "" {
		tc.name = name
	}
	d.last = tc
	if args != "" {
		d.seq++
		tc.args = append(tc.args, toolArg{seq: d.seq, text: args})
	}
}

// mergeToolCalls 把同一个调用的两份状态合起来（index 和 id 分别先到、后来才关联上）：参数按到达顺序拼，
// 编号和名字取非空的，映射里所有别名指向留下的那一份。
func (d *decoder) mergeToolCalls(a, b *toolCall) *toolCall {
	if a == b {
		return a
	}
	// 留下先出现的那份，块的顺序才稳定。
	if b.created < a.created {
		a, b = b, a
	}
	if a.id == "" {
		a.id = b.id
	}
	if a.name == "" {
		a.name = b.name
	}
	a.args = append(a.args, b.args...)
	sort.SliceStable(a.args, func(i, j int) bool { return a.args[i].seq < a.args[j].seq })
	// b 已经被合并，不再单独补发。
	b.done = true
	for i, c := range d.order {
		if c == b {
			d.order = append(d.order[:i], d.order[i+1:]...)
			break
		}
	}
	for k, c := range d.byIndex {
		if c == b {
			d.byIndex[k] = a
		}
	}
	for k, c := range d.byID {
		if c == b {
			d.byID[k] = a
		}
	}
	if d.last == b {
		d.last = a
	}
	return a
}

// flushTools 结束当前块，把所有攒着的工具调用按出现顺序补发成块。重复调用无副作用。
func (d *decoder) flushTools() {
	d.closeBlock()
	for _, tc := range d.order {
		if tc.done {
			continue
		}
		tc.done = true
		if tc.id == "" && tc.name == "" && len(tc.args) == 0 {
			continue
		}
		d.tools++
		name := tc.name
		if orig, ok := d.names[name]; ok {
			name = orig
		}
		d.openBlock(ir.KindToolUse, &ir.ToolUse{ID: tc.id, Name: name})
		for _, a := range tc.args {
			d.emit(ir.Event{Kind: ir.EvBlockDelta, Index: d.next - 1, Delta: ir.Delta{ArgsJSON: a.text}})
		}
		d.closeBlock()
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
	d.open = ""
}

// end 写结束事件：停止原因、用量、message_stop。只写一次。
func (d *decoder) end() {
	if d.done || !d.started {
		return
	}
	d.flushTools()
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
