package ir

import "rosetta/sdk/plugin"

// SideReader 是旁路请求（查额度、查套餐、查卡、用卡……，Attempt.Class 认出的那些）的读者：整个回复体算一个事件，
// 交给 Read 读成计量（例：额度窗口、套餐、卡、用卡的结果），马上可写出。以前三个插件各写几份一样的外壳（v0.1.9 合成一处）。
// 出错时照 Parse 读出的错误回（状态码、错误类型、错误信息）；Signal 不为 nil 时按它给信号（例：查额度和对话共用错误表），
// 为 nil 时不给信号（只回错误，不摘除号）。
type SideReader struct {
	Read   func(meters []plugin.Meter, body []byte) []plugin.Meter
	Parse  func(status int, body []byte) ErrorInfo
	Signal func(status int, h plugin.Header, body []byte) plugin.Signal
}

var _ plugin.UpstreamReader[Event] = (*SideReader)(nil)

// ReadHead 见 plugin.UpstreamReader：整个回复体算一个事件（Framer 为 nil）。
func (*SideReader) ReadHead(int, plugin.Header) plugin.Head { return plugin.Head{} }

// Feed 见 plugin.UpstreamReader：回复体读成计量；读不懂时 Read 什么都不交。
func (r *SideReader) Feed(ev plugin.RawEvent, out *plugin.Step[Event]) {
	out.Meter = r.Read(out.Meter, ev.Frame)
	out.Flush = true
}

// Finish 见 plugin.UpstreamReader。
func (*SideReader) Finish(*plugin.Step[Event]) bool { return true }

// Classify 见 plugin.UpstreamReader。
func (r *SideReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	v := plugin.Verdict{Failure: r.Parse(e.Status, e.Body).Failure()}
	if r.Signal != nil {
		v.Signal = r.Signal(e.Status, e.Header, e.Body)
	}
	return v
}
