package anthropic

import (
	"rosetta/sdk/convert"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// anthropic-sub 的读者：嵌 SDK 的读者（claude.RawReader、claude.Reader、claude.CountReader），只改写多出来的几样
// （docs/sdk.md 2.1“继承再改写”）：会话跟踪（track，thread.go）、线程重试（plan：threadSignal）、读完时把会话状态写回（Step.Session）。
// 用量的回复头、回复直通时只转白名单里的回复头由 HeadHook 加（replyHead）。

// replyHead 是 anthropic 读者的回复头说明：读用量的回复头（usageMeters）；回复直通、出错时只转白名单里的回复头（reply_headers）。
// 转换时 Keep 不起作用（回复是转换器写的，错误头只在直通时转）。
func replyHead(keep []string) func(convert.Header, convert.Head) convert.Head {
	return func(h convert.Header, head convert.Head) convert.Head {
		head.Meter, head.Keep = usageMeters(h), keep
		return head
	}
}

// rawReader 是回复直通时一次尝试的读者：claude.RawReader 加会话跟踪、线程重试。track、plan 为 nil 时（查额度）同 SDK 的。
type rawReader struct {
	claude.RawReader
	track *replyTracker
	plan  *threadPlan
}

// ReadHead 见 convert.UpstreamReader。
func (r *rawReader) ReadHead(status int, h convert.Header) convert.Head {
	if r.track != nil {
		r.track.head(h)
	}
	return r.RawReader.ReadHead(status, h)
}

// Feed 见 convert.UpstreamReader。
func (r *rawReader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	if r.track != nil {
		r.track.feed(sse.Of(ev))
	}
	r.RawReader.Feed(ev, out)
}

// Finish 见 convert.UpstreamReader：正常读完时把会话状态写回。
func (r *rawReader) Finish(out *convert.Step[ir.Event]) bool {
	done := r.RawReader.Finish(out)
	if done && r.Watch.Failure() == nil && r.track != nil {
		out.Session = r.track.state(r.plan)
	}
	return done
}

// Classify 见 convert.UpstreamReader：上游的错误回复照原状态、原文回；接着上一条发出去被拒时同节点再试（threadSignal）。
func (r *rawReader) Classify(e *convert.ErrReply) convert.Verdict {
	v := r.RawReader.Classify(e)
	v.Signal = threadSignal(r.plan, e.Status, v.Signal)
	return v
}

// reader 是转换时一次尝试的读者：claude.Reader 加会话跟踪、线程重试。
type reader struct {
	claude.Reader
	track *replyTracker
	plan  *threadPlan
}

// ReadHead 见 convert.UpstreamReader：回复一律按 SSE 切（请求总是 stream: true）。
func (r *reader) ReadHead(status int, h convert.Header) convert.Head {
	if r.track != nil {
		r.track.head(h)
	}
	return r.Reader.ReadHead(status, h)
}

// Feed 见 convert.UpstreamReader。坏的事件跳过。
func (r *reader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	if r.track != nil {
		r.track.feed(sse.Of(ev))
	}
	r.Reader.Feed(ev, out)
}

// Finish 见 convert.UpstreamReader：读完、没有失败时把会话状态写回。
func (r *reader) Finish(out *convert.Step[ir.Event]) bool {
	complete := r.Reader.Finish(out)
	if complete && out.Failure == nil && r.track != nil {
		out.Session = r.track.state(r.plan)
	}
	return complete
}

// Classify 见 convert.UpstreamReader。
func (r *reader) Classify(e *convert.ErrReply) convert.Verdict {
	v := r.Reader.Classify(e)
	v.Signal = threadSignal(r.plan, e.Status, v.Signal)
	return v
}

// threadSignal：接着上一条（thread: continue）发出去被拒（400、404、409：服务端的会话没了或对不上）时，同一节点再试一次。
// 失败的尝试让核心忘掉这条会话的状态，再试时新开（create，发完整历史）。官方遇到会话错误也是“这一轮改成无状态重发”
// （源码 Io()：other_thread_400、unsupported_request → resend this turn stateless）。错误码没见过，按状态码认（推断）。
func threadSignal(p *threadPlan, status int, s convert.Signal) convert.Signal {
	if p != nil && p.cont && (status == 400 || status == 404 || status == 409) {
		return convert.Signal{Then: convert.RetrySame, Times: 1, Reason: "thread_reset"}
	}
	return s
}
