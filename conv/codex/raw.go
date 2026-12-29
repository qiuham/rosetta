package codex

import (
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/sse"
)

// rawReader 是回复直通时一次尝试的读者：事件原样写给客户端，这里只看开没开内容块、结束没有、失败没有。
// 流式事件用转换时同一套解析；非流式时上游回一整个 response 对象（事件名为空），见 watcher.wholeEvents。
type rawReader struct {
	watch     responses.Watcher
	hdr       convert.Header
	now       time.Time
	marks     []string     // 这次尝试带着的重试标记
	errs      *llm.Common  // 错误表
	turnState string       // 本轮已接受的 x-codex-turn-state（OnceLock）
	tracker   *turnTracker // 拥有状态时：写回 Step.Session / 失败状态
	resp      string       // 上游回复编号（response.created 的 response.id）
}

// ReadHead 见 convert.UpstreamReader：回复一律按 SSE 切（请求照官方组装，一律要流式回复）。
// 以前按 Content-Type 选（直通时客户端的非流式请求原样发，上游回一整个 JSON）；第 2 步真实 Codex 实测，
// Responses Lite 的流式回复走到了“整段”那一支，被当成截断（见第 2 步报告），所以不再看 Content-Type。
func (r *rawReader) ReadHead(_ int, h convert.Header) convert.Head {
	r.hdr = h
	if s := h.Get("x-codex-turn-state"); s != "" {
		if r.tracker != nil {
			if r.tracker.observe(s) {
				r.turnState = r.tracker.token
			}
		} else if r.turnState == "" {
			r.turnState = s
		}
	}
	return convert.Head{Framer: sse.Framer, Meter: usageMeters(h), Raw: true}
}

// Feed 见 convert.UpstreamReader。先看失败再决定是否写原始帧：上下文超限不能把原失败帧写出去。
func (r *rawReader) Feed(ev convert.RawEvent, out *convert.Step[ir.Event]) {
	evs, err := r.watch.Feed(sse.Of(ev))
	if err != nil {
		out.Raw = append(out.Raw, ev)
		return
	}
	if fl := r.watch.Failure(); fl != nil {
		if info, ok := responses.ContextLengthError(fl.Status, fl.Body); ok {
			r.contextFailure(fl, info, out)
			return
		}
	}
	out.Raw = append(out.Raw, ev)
	r.emit(evs, out)
}

// contextFailure 写规范化上下文超限错误（不带原 Body）；调度信号仍走 classify 的完整优先级。
// classify 判为封号/停用时，错误体用 ParseErrorNoContext 保留非上下文错误。
func (r *rawReader) contextFailure(fl *ir.Failure, info ir.ErrorInfo, out *convert.Step[ir.Event]) {
	sig := withTurnState(carryRetryMarks(classify(r.errs, fl.Status, r.hdr, fl.Body, r.now, r.marks), r.marks), r.turnState)
	out.Raw, out.Events, out.Flush = nil, nil, false
	if sig.Kind == convert.KindDisabled {
		f := responses.ParseErrorNoContext(fl.Status, fl.Body).Failure()
		out.Failure, out.Signal = &f, sig
		return
	}
	f := info.Failure()
	out.Failure = &f
	out.Signal = sig
}

func (r *rawReader) emit(evs []ir.Event, out *convert.Step[ir.Event]) {
	for i := range evs {
		if m := evs[i].Message; evs[i].Kind == ir.EvMessageStart && m != nil && m.ID != "" {
			r.resp = m.ID
		}
	}
	out.Meter = ir.UsageMeters(out.Meter, evs)
	if fl := r.watch.Failure(); fl != nil {
		if info, ok := responses.ContextLengthError(fl.Status, fl.Body); ok {
			r.contextFailure(fl, info, out)
			return
		}
		out.Flush = ir.HasContent(evs)
		// 上游的错误事件原样当错误体：还没写内容时按推断的状态码回给客户端；写过内容时它已经在流里原样写出了。
		out.Failure = &convert.Failure{Status: fl.Status, Header: convert.Header{{Name: "Content-Type", Value: "application/json"}}, Body: fl.Body}
		out.Signal = withTurnState(carryRetryMarks(classify(r.errs, fl.Status, r.hdr, fl.Body, r.now, r.marks), r.marks), r.turnState)
		return
	}
	out.Flush = ir.HasContent(evs)
}

// Finish 见 convert.UpstreamReader。
func (r *rawReader) Finish(out *convert.Step[ir.Event]) bool {
	evs, complete := r.watch.Finish()
	r.emit(evs, out)
	if complete && out.Failure == nil && r.tracker != nil {
		r.tracker.setResp(r.resp)
		if r.tracker.shouldWriteSuccess() {
			out.Session = r.tracker.bytes()
		}
	}
	return complete
}

// FailureSession 见 convert.FailureState。
func (r *rawReader) FailureSession() []byte { return r.tracker.failureBytes() }

// Classify 见 convert.UpstreamReader：上游的错误回复照原状态、原文回；上下文超限规范化成 400 错误，
// 信号仍走完整 classify 优先级（封号优先）。
func (r *rawReader) Classify(e *convert.ErrReply) convert.Verdict {
	sig := withTurnState(carryRetryMarks(classify(r.errs, e.Status, e.Header, e.Body, r.now, r.marks), r.marks), r.turnState)
	if info, ok := responses.ContextLengthError(e.Status, e.Body); ok {
		if sig.Kind == convert.KindDisabled {
			return convert.Verdict{Signal: sig, Failure: responses.ParseErrorNoContext(e.Status, e.Body).Failure()}
		}
		return convert.Verdict{Signal: sig, Failure: info.Failure()}
	}
	return convert.Verdict{Signal: sig, Failure: convert.Failure{Status: e.Status, Header: e.Header, Body: e.Body}}
}
