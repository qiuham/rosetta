package claude

import (
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// Bearer 是 claude 格式的上游转换器，和 Upstream 的区别只有鉴权头：用 Authorization: Bearer，
// 不用 X-Api-Key。MiniMax、GLM、Kimi、阿里云百炼的 Anthropic 兼容端点都这样收 key；
// Anthropic 官方和 DeepSeek 的 Anthropic 端点用 X-Api-Key，仍用 Upstream。
type Bearer struct{}

var _ convert.Upstream[ir.Request, ir.Event] = Bearer{}

// Format 返回 claude。
func (Bearer) Format() string { return string(llm.FormatClaude) }

// Once 见 convert.Once：数 token 只试一次、不重试、不换号、不摘除。
func (Bearer) Once(op, _ string) bool { return op == llm.OpCountTokens }

// Options 见 Steps：Attempt.Opts 嵌了 Options 时取它，否则用标准值。
func (Bearer) Options(a *convert.Attempt) *Options { return Upstream{}.Options(a) }

// Headers 见 Steps：默认身份 → pass_headers 挑的客户端头 → headers 选项 → 鉴权槽 Authorization → 固定头。
func (Bearer) Headers(o *Options, in convert.Input[ir.Request], _ *convert.Attempt) convert.Header {
	h := o.Pass(o.Profile(o.Identity()), clientHeader(in))
	return o.AddFixed(append(o.Apply(h), convert.Field{Name: "Authorization", Slot: convert.SlotRequired}))
}

// Signal 见 Steps：和 Upstream 一样按错误表算信号。
func (Bearer) Signal(o *Options, a *convert.Attempt) Signaler { return Signal(&o.Common, a) }

// Head 见 Steps：原样返回。
func (Bearer) Head(_ *Options, _ *convert.Attempt, _ convert.Header, head convert.Head) convert.Head {
	return head
}

// Build 见 convert.Upstream：BuildWith(Bearer{}, …)。
func (b Bearer) Build(in convert.Input[ir.Request], a *convert.Attempt) (*convert.OutRequest, convert.UpstreamReader[ir.Event], error) {
	return BuildWith(b, in, a)
}
