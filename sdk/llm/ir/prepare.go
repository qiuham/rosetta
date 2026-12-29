package ir

import (
	"slices"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/session"
)

// 上游转换器共用的几样（以前每个格式、每个转换器各抄一份，v0.1.9 合成一处）。

// Prepare 是转换时发给上游前的中间值：复制一份 mid，写上会话（SessionID、UpstreamSession、Account），换成上游的模型名
// （llm.UpstreamModel），改系统提示（ApplySystem），补默认参数（ApplyParams），重试标记里有 strip_thinking 时删思考块。不改 mid。
func Prepare(mid *Request, c *llm.Common, a *convert.Attempt) *Request {
	r := mid.Clone()
	r.SessionID, r.UpstreamSession, r.Account = a.StickyKey, session.Upstream(session.Key(a.Caller, a.ClientFormat, a.StickyKey), a.Node), a.Node
	r.Model = llm.UpstreamModel(a, c, r.Model)
	ApplySystem(r, c)
	ApplyParams(r, c)
	if slices.Contains(a.Marks, llm.MarkStripThinking) {
		StripThinking(r)
	}
	return r
}

// FillMessage 给消息开始事件补上游没给的回复编号（id）和创建时刻（created，Unix 秒）。
func FillMessage(evs []Event, id string, created int64) {
	for i := range evs {
		if m := evs[i].Message; evs[i].Kind == EvMessageStart && m != nil {
			if m.ID == "" {
				m.ID = id
			}
			if m.Created == 0 {
				m.Created = created
			}
		}
	}
}

// Failure 把读出的上游错误写成核心的失败：状态码、错误类型、错误信息，Detail 是它自己（客户端写者按它写本格式的错误体）。
func (e ErrorInfo) Failure() convert.Failure {
	return convert.Failure{Status: e.Status, Code: string(e.Type), Message: e.Message, Detail: e}
}
