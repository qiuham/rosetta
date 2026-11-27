package codex

import (
	"time"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// rawReader 是回复直通时一次尝试的读者：事件原样写给客户端，这里只看开没开内容块、结束没有、失败没有。
// 流式事件用转换时同一套解析；非流式时上游回一整个 response 对象（事件名为空），见 watcher.wholeEvents。
type rawReader struct {
	watch     responses.Watcher
	hdr       plugin.Header
	now       time.Time
	marks     []string    // 这次尝试带着的重试标记
	errs      *llm.Common // 错误表
	turnState string      // 服务端给的 x-codex-turn-state
}

// ReadHead 见 plugin.UpstreamReader：回复一律按 SSE 切（请求照官方组装，一律要流式回复）。
// 以前按 Content-Type 选（直通时客户端的非流式请求原样发，上游回一整个 JSON）；第 2 步真实 Codex 实测，
// Responses Lite 的流式回复走到了“整段”那一支，被当成截断（见第 2 步报告），所以不再看 Content-Type。
func (r *rawReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	if s := h.Get("x-codex-turn-state"); s != "" {
		r.turnState = s
	}
	return plugin.Head{Framer: sse.Framer, Meter: usageMeters(h)}
}

// Feed 见 plugin.UpstreamReader。
func (r *rawReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw = append(out.Raw, ev)
	evs, err := r.watch.Feed(sse.Of(ev))
	if err != nil {
		return
	}
	r.emit(evs, out)
}

func (r *rawReader) emit(evs []ir.Event, out *plugin.Step[ir.Event]) {
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.watch.Failure(); fl != nil {
		// 上游的错误事件原样当错误体：还没写内容时按推断的状态码回给客户端；写过内容时它已经在流里原样写出了。
		out.Failure = &plugin.Failure{Status: fl.Status, Header: plugin.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = withTurnState(classify(r.errs, fl.Status, r.hdr, fl.Body, r.now, r.marks), r.turnState)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *rawReader) Finish(out *plugin.Step[ir.Event]) bool {
	evs, complete := r.watch.Finish()
	r.emit(evs, out)
	return complete
}

// Classify 见 plugin.UpstreamReader：上游的错误回复照原状态、原文回。
func (r *rawReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: withTurnState(classify(r.errs, e.Status, e.Header, e.Body, r.now, r.marks), r.turnState),
		Failure: plugin.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}
