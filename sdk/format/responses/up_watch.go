package responses

import (
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// watcher 是直接转发时的看流器。流式事件交给 decoder；整包回复自己认。
type Watcher struct{ *Decoder }

// Feed 同 decoder.Feed，多认一种整包回复。
func (w *Watcher) Feed(ev *sse.Event) ([]ir.Event, error) {
	if ev.Name != "" || ev.Data.JSON == nil || StrField(ev.Data.JSON, "object") != "response" {
		return w.Decoder.Feed(ev)
	}
	out := w.wholeEvents(ev.Data.JSON)
	if len(out) == 0 {
		return []ir.Event{{Kind: ir.EvRaw, Raw: ev}}, nil
	}
	out[len(out)-1].Raw = ev
	return out, nil
}

// wholeEvents 认非流式的整包回复 {"object":"response","status":…,"output":[…]}：
// completed、incomplete 算结束，output 不空时算有内容，usage 挂在结束事件上（交 token 计量）；failed 记失败。
func (w *Watcher) wholeEvents(n *jsonv.Node) []ir.Event {
	switch StrField(n, "status") {
	case "failed":
		w.fail(RawOf(n.Get("error")))
		return nil
	case "completed", "incomplete":
		w.done = true
		out := []ir.Event{{Kind: ir.EvMessageStart, Message: &ir.MessageInfo{ID: StrField(n, "id"), Model: StrField(n, "model")}}}
		if o := n.Get("output"); o != nil && o.Kind() == jsonv.KindArray && o.Len() > 0 {
			out = append(out, ir.Event{Kind: ir.EvBlockStart, Block: &ir.Block{Kind: ir.KindOpaque}}, ir.Event{Kind: ir.EvBlockStop})
		}
		stop := ir.Event{Kind: ir.EvMessageStop}
		if u := ObjField(n, "usage"); u != nil {
			stop.Usage = usageOf(readUsage(u))
		}
		return append(out, stop)
	}
	return nil
}
