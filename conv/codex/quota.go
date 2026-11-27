package codex

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

// 查额度（请求类别 llm.ClassQuotaQuery：管理员在号卡片上点“查额度”，app/probe.go）。
//
// 照交互式 Codex 0.172.0 启动时发的 GET https://chatgpt.com/backend-api/wham/usage（样本 tui-unset、tui-openai 的
// side/*-wham_usage.*，每段两次；codex exec 的样本里没有这个请求）。HTTP/2，头照样本：user-agent（交互式的，
// originator 是 tui_originator）、authorization、chatgpt-account-id、x-openai-codex-luna-reserve: 1、accept: */*、
// accept-encoding: zstd,gzip。cookie 不写：官方的 cookie 是别的附带请求里服务端设的，网关不发那些请求（同对话请求，见 conv.go）。
// 地址：节点地址去掉结尾的 /codex（官方是 chatgpt_base_url 加 /wham/usage）。连接照选项 tls（和对话的 HTTP 连接同一份档案）。
// replace_headers 时不写 user-agent；客户端转来的头（pass_headers）和 headers 选项照对话请求改。
//
// 回复（样本 side/*-wham_usage.resp.body；CPA 管理网页 features/quota/providers/codex/data.ts 读同样的字段）：
//
//	{"plan_type":"pro","rate_limit":{"allowed":true,"limit_reached":false,
//	  "primary_window":{"used_percent":0,"limit_window_seconds":604800,"reset_after_seconds":481126,"reset_at":1795976634},
//	  "secondary_window":null},"additional_rate_limits":null,…}
//
// 读 rate_limit 的 primary_window、secondary_window（窗口名 codex.primary、codex.secondary，和对话回复头 x-codex-primary-* 是同一个
// 窗口，记进数据库的是同一行），和 additional_rate_limits 里每一项的 rate_limit（管 limit_name 那些模型；样本里是 null，
// 字段照 CPA 的类型 CodexAdditionalRateLimit，推断，没见过真实的）。窗口长度不大于 0 的跳过（同回复头）。
// credits（点数余额）、code_review_rate_limit（代码审查）、spend_control 不记。

// quotaRequest 组装查额度的请求。节点地址不是 …/codex 结尾时查不了。
// raw 是客户端请求（业务包自己发的有头没体，可以是 nil），只取它的头给 pass_headers。
func quotaRequest(o *Options, a *plugin.Attempt, raw *plugin.Req) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event], error) {
	var client plugin.Header
	if raw != nil {
		client = raw.Header
	}
	base, ok := strings.CutSuffix(strings.TrimRight(a.BaseURL, "/"), "/codex")
	if !ok {
		return nil, nil, fmt.Errorf("号 %s 的地址不是 …/backend-api/codex，查不了额度", a.Node)
	}
	h := make(plugin.Header, 0, 8)
	if !o.ReplaceHeaders {
		h = append(h, field("user-agent", headers{o: o, orig: o.TUIOriginator}.userAgent()))
	}
	h = append(h, plugin.Field{Name: "authorization", Slot: plugin.SlotRequired}, plugin.Field{Name: "chatgpt-account-id", Slot: plugin.SlotOptional},
		field("x-openai-codex-luna-reserve", "1"), field("accept", "*/*"), field("accept-encoding", o.AcceptEncoding))
	out := &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "GET", Base: base, Path: o.QuotaPath, Header: o.Apply(o.Pass(h, client)), TLS: o.TLS}
	return out, &quotaReader{errs: &o.Common, now: a.Now, marks: a.Marks, o: o, attrs: a.NodeAttrs}, nil
}

// quotaReader 读查额度的回复：整个回复体一个事件，读出额度窗口交成计量。
type quotaReader struct {
	errs  *llm.Common
	now   time.Time
	marks []string
	o     *Options     // 套餐名表（plan.go）
	attrs plugin.Attrs // 凭据属性：id_token 里的套餐（plan.go）
}

// ReadHead 见 plugin.UpstreamReader：整个回复体算一个事件（Framer 为 nil）。
func (r *quotaReader) ReadHead(int, plugin.Header) plugin.Head { return plugin.Head{} }

// Feed 见 plugin.UpstreamReader。回复写不成 JSON 时一个窗口也不交。
func (r *quotaReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Meter = whamMeters(out.Meter, ev.Frame, r.now)
	if r.o != nil {
		out.Meter = llm.AppendPlan(out.Meter, planName(r.o, replyPlan(ev.Frame), r.attrs))
	}
	out.Flush = true
}

// Finish 见 plugin.UpstreamReader。
func (r *quotaReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：同对话请求的错误表。
func (r *quotaReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	info := responses.ParseError(e.Status, e.Body)
	return plugin.Verdict{Signal: classify(r.errs, e.Status, e.Header, e.Body, r.now, r.marks),
		Failure: plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}

// whamWindow 是回复里的一个窗口。
type whamWindow struct {
	UsedPercent       *float64 `json:"used_percent"`
	LimitWindowSecond int64    `json:"limit_window_seconds"`
	ResetAfterSeconds int64    `json:"reset_after_seconds"`
	ResetAt           int64    `json:"reset_at"`
}

// whamLimit 是一组窗口（rate_limit）。
type whamLimit struct {
	Primary   *whamWindow `json:"primary_window"`
	Secondary *whamWindow `json:"secondary_window"`
}

// whamMeters 读 wham/usage 的回复体 b（见文件开头），把窗口接在 ms 后面。now 是这次尝试开始的时刻（只有 reset_after_seconds 时用）。
func whamMeters(ms []plugin.Meter, b []byte, now time.Time) []plugin.Meter {
	var v struct {
		RateLimit  *whamLimit `json:"rate_limit"`
		Additional []struct {
			LimitName      string     `json:"limit_name"`
			MeteredFeature string     `json:"metered_feature"`
			RateLimit      *whamLimit `json:"rate_limit"`
		} `json:"additional_rate_limits"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ms
	}
	ms = appendWham(ms, "codex", "", v.RateLimit, now)
	for i, x := range v.Additional {
		scope := x.LimitName
		if scope == "" {
			scope = x.MeteredFeature
		}
		ms = appendWham(ms, "codex.extra"+strconv.Itoa(i), scope, x.RateLimit, now)
	}
	return ms
}

// appendWham 交一组的两个窗口：<prefix>.primary、<prefix>.secondary。
func appendWham(ms []plugin.Meter, prefix, scope string, l *whamLimit, now time.Time) []plugin.Meter {
	if l == nil {
		return ms
	}
	for _, w := range [...]struct {
		name string
		win  *whamWindow
	}{{prefix + ".primary", l.Primary}, {prefix + ".secondary", l.Secondary}} {
		if w.win == nil || w.win.UsedPercent == nil || w.win.LimitWindowSecond/60 <= 0 {
			continue
		}
		q := llm.QuotaWindow{Scope: scope, Minutes: int(w.win.LimitWindowSecond / 60), UsedPercent: *w.win.UsedPercent, ResetAt: w.win.ResetAt}
		if q.ResetAt <= 0 && w.win.ResetAfterSeconds > 0 {
			q.ResetAt = now.Unix() + w.win.ResetAfterSeconds
		}
		ms = llm.AppendQuota(ms, w.name, q)
	}
	return ms
}
