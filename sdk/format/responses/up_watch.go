package responses

import (
	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// watcher 是直接转发时的看流器。流式事件交给 decoder；整包回复自己认。
type Watcher struct{ *Decoder }

// Feed 同 decoder.Feed，多认一种整包回复；解码器不认的输出项（例 custom_tool_call：Codex 改文件的 apply_patch，
// web_search_call）开始时也算有内容。回复是直通的（事件原样写给客户端），只要知道上游开始回东西了：以前只认文字、思考、
// 函数调用，模型调 apply_patch 的回复被当成空回复回 502（11-30 winter 的 Codex 请求）。
func (w *Watcher) Feed(ev *sse.Event) ([]ir.Event, error) {
	if ev.Name != "" || ev.Data.JSON == nil || StrField(ev.Data.JSON, "object") != "response" {
		evs, err := w.Decoder.Feed(ev)
		if err == nil && otherItem(ev) {
			evs = append(evs, ir.Event{Kind: ir.EvBlockStart, Block: &ir.Block{Kind: ir.KindOpaque}}, ir.Event{Kind: ir.EvBlockStop})
		}
		return evs, err
	}
	out := w.wholeEvents(ev.Data.JSON)
	if len(out) == 0 {
		return []ir.Event{{Kind: ir.EvRaw, Raw: ev}}, nil
	}
	out[len(out)-1].Raw = ev
	return out, nil
}

// otherItem 报告 ev 是解码器不认的输出项开始（response.output_item.added，项的种类不在 knownItems 里）。
func otherItem(ev *sse.Event) bool {
	n := ev.Data.JSON
	if n == nil || StrField(n, "type") != "response.output_item.added" {
		return false
	}
	t := StrField(ObjField(n, "item"), "type")
	return t != "" && !knownItems[t]
}

// wholeEvents 认非流式的整包回复 {"object":"response","status":…,"output":[…]}：
// completed、incomplete 算结束，output 不空时算有内容，usage 挂在结束事件上（交 token 计量）；failed 记失败。
func (w *Watcher) wholeEvents(n *jsonv.Node) []ir.Event {
	switch StrField(n, "status") {
	case "failed":
		w.failEvent(RawOf(n), firstValidError(RawOf(n.Get("error"))))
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
