package fakecodex

import "strings"

// builder 攒一条流的事件，给每个事件编 sequence_number。
type builder struct {
	respID string // response.metadata 的 response_id
	events []Event
}

func (b *builder) add(name string, data map[string]any) {
	data["type"] = name
	data["sequence_number"] = len(b.events)
	b.events = append(b.events, Event{Name: name, Data: mustJSON(data)})
}

// item 发一个输出项的全部事件，返回 output_item.done 里的 item（response.completed 的 output 要用）。
func (b *builder) item(idx int, it Item) map[string]any {
	switch it.typ {
	case "reasoning":
		return b.reasoning(idx, it)
	case "function_call":
		return b.call(idx, it)
	}
	return b.message(idx, it)
}

func (b *builder) reasoning(idx int, it Item) map[string]any {
	b.add("response.output_item.added", map[string]any{
		"output_index": idx,
		"item":         map[string]any{"id": it.id, "type": "reasoning", "summary": []any{}},
	})
	summary := []any{}
	if it.text != "" {
		for si, part := range strings.Split(it.text, "\n\n") {
			ref := func(m map[string]any) map[string]any {
				m["item_id"], m["output_index"], m["summary_index"] = it.id, idx, si
				return m
			}
			b.add("response.reasoning_summary_part.added", ref(map[string]any{"part": map[string]any{"type": "summary_text", "text": ""}}))
			for _, d := range halves(part) {
				b.add("response.reasoning_summary_text.delta", ref(map[string]any{"delta": d}))
			}
			b.add("response.reasoning_summary_text.done", ref(map[string]any{"text": part}))
			b.add("response.reasoning_summary_part.done", ref(map[string]any{"part": map[string]any{"type": "summary_text", "text": part}}))
			summary = append(summary, map[string]any{"type": "summary_text", "text": part})
		}
	}
	done := map[string]any{"id": it.id, "type": "reasoning", "summary": summary, "encrypted_content": it.encrypted}
	b.add("response.output_item.done", map[string]any{"output_index": idx, "item": done})
	return done
}

func (b *builder) message(idx int, it Item) map[string]any {
	added := map[string]any{"id": it.id, "type": "message", "status": "in_progress", "role": "assistant", "content": []any{}}
	if it.phase != "" {
		added["phase"] = it.phase
	}
	b.add("response.output_item.added", map[string]any{"output_index": idx, "item": added})
	ref := func(m map[string]any) map[string]any {
		m["item_id"], m["output_index"], m["content_index"] = it.id, idx, 0
		return m
	}
	b.add("response.content_part.added", ref(map[string]any{"part": map[string]any{"type": "output_text", "text": "", "annotations": []any{}}}))
	for _, d := range halves(it.text) {
		b.add("response.output_text.delta", ref(map[string]any{"delta": d}))
	}
	b.add("response.metadata", map[string]any{"response_id": b.respID, "metadata": moderation()})
	b.add("response.output_text.done", ref(map[string]any{"text": it.text}))
	part := map[string]any{"type": "output_text", "text": it.text, "annotations": []any{}}
	b.add("response.content_part.done", ref(map[string]any{"part": part}))
	done := map[string]any{"id": it.id, "type": "message", "status": "completed", "role": "assistant", "content": []any{part}}
	if it.phase != "" {
		done["phase"] = it.phase
	}
	b.add("response.output_item.done", map[string]any{"output_index": idx, "item": done})
	return done
}

// moderation 是合成的审核结果。真上游在 output_text.done 之前发一个 response.metadata，
// 内容是一大段审核结果（docs/host.md 第十八节）；这里只留外层的样子，没有真实内容。
func moderation() map[string]any {
	return map[string]any{"openai_chatgpt_moderation_metadata": map[string]any{
		"prompt": map[string]any{"omnimod": map[string]any{"protection_type": "omnimod", "outputs": []any{}}},
	}}
}

func (b *builder) call(idx int, it Item) map[string]any {
	item := func(status, args string) map[string]any {
		return map[string]any{"id": it.id, "type": "function_call", "status": status, "call_id": it.callID, "name": it.name, "arguments": args}
	}
	b.add("response.output_item.added", map[string]any{"output_index": idx, "item": item("in_progress", "")})
	for _, d := range halves(it.text) {
		b.add("response.function_call_arguments.delta", map[string]any{"item_id": it.id, "output_index": idx, "delta": d})
	}
	b.add("response.function_call_arguments.done", map[string]any{"item_id": it.id, "output_index": idx, "arguments": it.text})
	done := item("completed", it.text)
	b.add("response.output_item.done", map[string]any{"output_index": idx, "item": done})
	return done
}
