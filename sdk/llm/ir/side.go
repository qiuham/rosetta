package ir

import "rosetta/sdk/convert"

// SideReader 是旁路请求（查额度、查套餐、查卡、用卡……，Attempt.Class 认出的那些）的读者：整个回复体算一个事件，
// 交给 Read 读成计量（例：额度窗口、套餐、卡、用卡的结果），马上可写出。以前三个转换器各写几份一样的外壳（v0.1.9 合成一处）。
// 出错时照 Parse 读出的错误回（状态码、错误类型、错误信息）；Signal 不为 nil 时按它给信号（例：查额度和对话共用错误表），
// 为 nil 时不给信号（只回错误，不摘除号）。
type SideReader struct {
	Read   func(meters []convert.Meter, body []byte) []convert.Meter
	Parse  func(status int, body []byte) ErrorInfo
	Signal func(status int, h convert.Header, body []byte) convert.Signal
}

var _ convert.UpstreamReader[Event] = (*SideReader)(nil)

// ReadHead 见 convert.UpstreamReader：整个回复体算一个事件（Framer 为 nil）。
func (*SideReader) ReadHead(int, convert.Header) convert.Head { return convert.Head{} }

// Feed 见 convert.UpstreamReader：回复体读成计量；读不懂时 Read 什么都不交。
func (r *SideReader) Feed(ev convert.RawEvent, out *convert.Step[Event]) {
	out.Meter = r.Read(out.Meter, ev.Frame)
	out.Flush = true
}

// Finish 见 convert.UpstreamReader。
func (*SideReader) Finish(*convert.Step[Event]) bool { return true }

// Classify 见 convert.UpstreamReader。
func (r *SideReader) Classify(e *convert.ErrReply) convert.Verdict {
	v := convert.Verdict{Failure: r.Parse(e.Status, e.Body).Failure()}
	if r.Signal != nil {
		v.Signal = r.Signal(e.Status, e.Header, e.Body)
	}
	return v
}
