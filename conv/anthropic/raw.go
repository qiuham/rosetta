package anthropic

import (
	"strings"

	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
	"rosetta/sdk/sse"
)

// rawReader 是回复直通时一次尝试的读者：事件原样写给客户端，这里只看开没开内容块、结束没有、失败没有
// （以前 pipeline 的直接转发用 codec/claude 的 WatchStream 看流）。
// 回复是 SSE 时按 SSE 切；不是 SSE（非流式的整包回复）时整个报文体算一个事件。
type rawReader struct {
	watch claude.Watcher
	hdr   plugin.Header
	sig   signaler
	track *replyTracker // anthropic-sub：记会话状态（thread.go）；别的转换器是 nil
	plan  *threadPlan
	keep  []string // 能转给客户端的上游回复头（plugin.Head.Keep）：anthropic-sub、anthropic-key 是 replyHeaders
}

// signaler 按上游的错误算信号：状态码、回复头、错误体。
type signaler func(status int, h plugin.Header, body []byte) plugin.Signal

// ReadHead 见 plugin.UpstreamReader。
func (r *rawReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	r.hdr = h
	if r.track != nil {
		r.track.head(h)
	}
	if strings.HasPrefix(h.Get("Content-Type"), "text/event-stream") {
		return plugin.Head{Framer: sse.Framer, Meter: usageMeters(h), Keep: r.keep}
	}
	return plugin.Head{Framer: plugin.WholeBody, Meter: usageMeters(h), Keep: r.keep}
}

// Feed 见 plugin.UpstreamReader。
func (r *rawReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw = append(out.Raw, ev)
	e := sse.Of(ev)
	if r.track != nil {
		r.track.feed(e)
	}
	evs := r.watch.Feed(e)
	out.Events = append(out.Events, evs...)
	out.Flush = ir.HasContent(evs)
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.watch.Failure(); fl != nil {
		// 上游的错误事件原样当错误体：还没写内容时按推断的状态码回给客户端；写过内容时它已经在流里原样写出了。
		out.Failure = &plugin.Failure{Status: fl.Status, Header: plugin.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = r.sig(fl.Status, r.hdr, fl.Body)
	}
}

// Finish 见 plugin.UpstreamReader。
func (r *rawReader) Finish(out *plugin.Step[ir.Event]) bool {
	if r.watch.Done() && r.watch.Failure() == nil && r.track != nil {
		out.Session = r.track.state(r.plan)
	}
	return r.watch.Done()
}

// Classify 见 plugin.UpstreamReader：上游的错误回复照原状态、原文回。
func (r *rawReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: threadSignal(r.plan, e.Status, r.sig(e.Status, e.Header, e.Body)),
		Failure: plugin.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}

// threadSignal：接着上一条（thread: continue）发出去被拒（400、404、409：服务端的会话没了或对不上）时，同一节点再试一次。
// 失败的尝试让核心忘掉这条会话的状态，再试时新开（create，发完整历史）。官方遇到会话错误也是“这一轮改成无状态重发”
// （源码 Io()：other_thread_400、unsupported_request → resend this turn stateless）。错误码没见过，按状态码认（推断）。
func threadSignal(p *threadPlan, status int, s plugin.Signal) plugin.Signal {
	if p != nil && p.cont && (status == 400 || status == 404 || status == 409) {
		return plugin.Signal{Then: plugin.RetrySame, Times: 1, Reason: "thread_reset"}
	}
	return s
}

// countReader 是数 token（操作 count_tokens）的读者：上游的回复整个原样回（以前 pipeline 的 forwardCount）。
// 不重试、不换节点、不查错误表。keep 同 rawReader.keep。
type countReader struct{ keep []string }

// ReadHead 见 plugin.UpstreamReader：整个报文体算一个事件。
func (r countReader) ReadHead(_ int, h plugin.Header) plugin.Head {
	return plugin.Head{Framer: plugin.WholeBody, Meter: usageMeters(h), Keep: r.keep}
}

// Feed 见 plugin.UpstreamReader：报文体就是回复，马上可写出。
func (countReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Raw, out.Flush = append(out.Raw, ev), true
}

// Finish 见 plugin.UpstreamReader。
func (countReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：照原状态、原文回，不重试。
func (countReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	return plugin.Verdict{Signal: plugin.Signal{Then: plugin.Return}, Failure: plugin.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}
