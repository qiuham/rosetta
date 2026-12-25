package responses

import (
	"encoding/json"
	"strings"

	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// itemKey 认一个输出项：有 output_index 时用它（byIndex），否则用 item_id。零值表示认不出。
type itemKey struct {
	byIndex bool
	index   int
	id      string
}

// keyOf 认出事件属于哪个输出项。优先用 output_index；没有时按 item_id 查别名表。
// 都没有时返回零值。
func (d *Decoder) keyOf(w *wireEvent) itemKey {
	var key itemKey
	if w.HasIndex {
		key = itemKey{byIndex: true, index: w.Index}
	}
	ids := [3]string{w.ItemID}
	if w.HasItem {
		ids[1], ids[2] = w.Item.ID, w.Item.CallID
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		if k, ok := d.alias[id]; ok && key == (itemKey{}) {
			key = k
		}
	}
	if key == (itemKey{}) {
		for _, id := range ids {
			if id != "" {
				key = itemKey{id: id}
				break
			}
		}
	}
	for _, id := range ids {
		if id != "" && key != (itemKey{}) {
			d.alias[id] = key
		}
	}
	return key
}

// route 把属于输出项的事件交给那个项：是当前项就马上处理，否则排队。
func (d *Decoder) route(w *wireEvent) {
	key := d.keyOf(w)
	if key == (itemKey{}) && d.active != nil {
		key = d.active.key
	}
	it := d.items[key]
	if it == nil {
		typ := itemEvents[w.Type]
		if w.HasItem {
			typ = w.Item.Type
		}
		if !knownItems[typ] {
			return
		}
		it = &item{key: key, typ: typ}
		d.items[key] = it
	}
	if it.closed {
		return
	}
	if d.active == nil && len(d.pending) == 0 {
		d.active = it
	}
	if d.active != it {
		cp := *w // w 在 Feed 的栈上，排队要留一份
		it.buf = append(it.buf, &cp)
		if !it.queued {
			it.queued = true
			d.pending = append(d.pending, it)
		}
		return
	}
	d.apply(it, w)
	d.advance()
}

// advance 在当前项结束后，按到达顺序补发排队的项。
func (d *Decoder) advance() {
	for (d.active == nil || d.active.closed) && len(d.pending) > 0 {
		it := d.pending[0]
		d.pending = d.pending[1:]
		it.queued = false
		d.active = it
		buf := it.buf
		it.buf = nil
		for _, w := range buf {
			if !it.closed {
				d.apply(it, w)
			}
		}
	}
	if d.active != nil && d.active.closed {
		d.active = nil
	}
}

// flushAll 在结束事件到达时，把还没结束的项全部收尾：排队的事件补发，开着的块结束。
func (d *Decoder) flushAll() {
	for {
		if d.active != nil {
			d.closeItem(d.active)
			d.active = nil
		}
		if len(d.pending) == 0 {
			return
		}
		d.advance()
	}
}

func (d *Decoder) apply(it *item, w *wireEvent) {
	if w.HasItem {
		it.learn(&w.Item)
	}
	switch w.Type {
	case "response.output_item.added":
		d.itemAdded(it)
	case "response.output_item.done":
		d.itemDone(it, w.item())
	case "response.content_part.added":
		if w.HasPart && isTextPart(w.Part.Type) {
			d.startText(it)
		}
	case "response.content_part.done":
		d.partDone(it, w.part())
	case "response.output_text.delta", "response.refusal.delta":
		d.textDelta(it, w.Delta)
	case "response.reasoning_summary_part.added":
		if it.text {
			d.thinkingDelta(it, "\n\n")
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		d.thinkingDelta(it, w.Delta)
	case "response.function_call_arguments.delta":
		it.args += w.Delta
		it.argsDelta = true
		d.flushArgs(it)
	case "response.function_call_arguments.done":
		it.setArgs(w.Arguments)
		it.argsDelta = true
		d.flushArgs(it)
	}
}

// learn 从 item 对象里记下种类、编号、名字。
func (it *item) learn(x *wireItem) {
	if knownItems[x.Type] {
		it.typ = x.Type
	}
	if x.ID != "" {
		it.id = x.ID
	}
	if x.Phase != "" {
		it.phase = x.Phase
	}
	if x.CallID != "" {
		it.callID = x.CallID
	}
	if x.Name != "" {
		it.name = x.Name
	}
}

// setArgs 收到完整参数时：没收到过增量就整段用；收到过、而且完整参数以已收到的开头，用完整参数补齐。
func (it *item) setArgs(full string) {
	if full == "" {
		return
	}
	if !it.argsDelta || strings.HasPrefix(full, it.args) {
		it.args = full
	}
}

// itemAdded：工具调用知道名字就开块。reasoning 项不在这里开块，见 DecodeStream 要点 2。
func (d *Decoder) itemAdded(it *item) {
	if it.typ == "function_call" {
		d.startCall(it)
	}
}

func (d *Decoder) itemDone(it *item, x *wireItem) {
	switch it.typ {
	case "reasoning":
		d.reasoningDone(it, x)
	case "message":
		d.messageDone(it, x)
	case "function_call":
		if x != nil {
			it.setArgs(x.Arguments)
		}
		d.startCall(it)
		d.flushArgs(it)
	}
	d.closeItem(it)
}

// closeItem 结束一个项：它开着的块结束，工具调用记下编号。
func (d *Decoder) closeItem(it *item) {
	if it.typ == "function_call" && !it.started && it.name != "" {
		d.startCall(it)
		d.flushArgs(it)
	}
	if d.open != nil && d.open.owner == it {
		d.stopBlock()
	}
	if it.started {
		d.calls[it.callID] = true
	}
	it.closed = true
}

// startText 给 message 项开一个文字块。消息项带 phase 时文字块带 Phase。
func (d *Decoder) startText(it *item) {
	if d.openOf(it, ir.KindText) != nil && !d.open.delta {
		return
	}
	d.startBlock(it, textBlock(it.phase))
}

// phaseFinal 是最终回答的 phase。真上游给最终回答也标它（docs/host.md 第十八节）。
const phaseFinal = "final_answer"

// textBlock 是一个文字块。phase 是 commentary 这类中间解说时，Ext[responses].Known 里也放一份，
// 入口格式包把它放进签名，客户端下一轮带回来时靠它还原。
// final_answer 不放：最终回答下一轮不带 phase，入口格式包也就不用在它后面补签名块。
func textBlock(phase string) *ir.Block {
	b := &ir.Block{Kind: ir.KindText, Phase: phase}
	if phase != "" && phase != phaseFinal {
		b.Ext = ir.Ext{llm.FormatResponses: {Known: map[string]json.RawMessage{"phase": jsonString(phase)}}}
	}
	return b
}

func (d *Decoder) textDelta(it *item, s string) {
	if d.openOf(it, ir.KindText) == nil {
		d.startText(it)
	}
	it.text = true
	d.delta(ir.Delta{Text: s})
}

// partDone 结束一个内容部分。整段都没收到增量时，用 part.text 补一个增量。
func (d *Decoder) partDone(it *item, p *wirePart) {
	b := d.openOf(it, ir.KindText)
	if b == nil {
		return
	}
	if !b.delta && p != nil && p.partText() != "" {
		it.text = true
		d.delta(ir.Delta{Text: p.partText()})
	}
	d.stopBlock()
}

// messageDone：消息项没收到过文字时，用 item.content 补出文字块（每个内容部分一块）。
func (d *Decoder) messageDone(it *item, x *wireItem) {
	if d.open != nil && d.open.owner == it {
		d.stopBlock()
	}
	if it.text || x == nil {
		return
	}
	x.parts("content", func(p wirePart) {
		if !isTextPart(p.Type) || p.partText() == "" {
			return
		}
		d.startBlock(it, textBlock(it.phase))
		d.delta(ir.Delta{Text: p.partText()})
		d.stopBlock()
	})
	it.text = true
}

func (d *Decoder) thinkingDelta(it *item, s string) {
	if s == "" {
		return
	}
	if d.openOf(it, ir.KindThinking) == nil {
		d.startBlock(it, &ir.Block{Kind: ir.KindThinking})
	}
	it.text = true
	d.delta(ir.Delta{Thinking: s})
}

// reasoningDone：没收到过摘要增量时用 item.summary 补；有 encrypted_content 时发签名增量；再结束块。
func (d *Decoder) reasoningDone(it *item, x *wireItem) {
	if d.openOf(it, ir.KindThinking) == nil {
		d.startBlock(it, &ir.Block{Kind: ir.KindThinking})
	}
	if x == nil {
		return
	}
	if !it.text {
		var parts []string
		x.parts("summary", func(p wirePart) {
			if p.Text != "" {
				parts = append(parts, p.Text)
			}
		})
		d.thinkingDelta(it, strings.Join(parts, "\n\n"))
	}
	if x.EncryptedContent == "" {
		return
	}
	known := map[string]json.RawMessage{"encrypted_content": jsonString(x.EncryptedContent)}
	if it.id != "" {
		known["id"] = jsonString(it.id)
	}
	if d.acct != "" {
		known["acct"] = jsonString(d.acct)
	}
	d.delta(ir.Delta{Ext: ir.Ext{llm.FormatResponses: {Known: known, Model: d.model}}})
}

// startCall 开工具调用块。名字还不知道时先不开，等 output_item.done 带来名字。
func (d *Decoder) startCall(it *item) {
	if it.started || it.name == "" {
		return
	}
	name := it.name
	if orig, ok := d.names[name]; ok {
		name = orig
	}
	it.started = true
	d.toolUsed = true
	d.startBlock(it, &ir.Block{Kind: ir.KindToolUse, ToolUse: &ir.ToolUse{ID: it.callID, Name: name}})
}

// flushArgs 把还没发出的参数作为一个增量发出。
func (d *Decoder) flushArgs(it *item) {
	if !it.started || d.openOf(it, ir.KindToolUse) == nil || it.emitted >= len(it.args) {
		return
	}
	d.delta(ir.Delta{ArgsJSON: it.args[it.emitted:]})
	it.emitted = len(it.args)
}
