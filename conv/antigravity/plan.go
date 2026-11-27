package antigravity

import (
	"encoding/json"

	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/plugin"
)

// 订阅套餐（v4-plans，11-27）：查额度时先发 loadCodeAssist（类别 llm.ClassPlanQuery），从回复里认。
//
// 请求照 agy 1.5.16 的 POST /v1internal:loadCodeAssist（样本 tui-unset/two-turn/side/002 等，有请求体的 20 个；agy 启动时
// loadCodeAssist 在 retrieveUserQuotaSummary 前面）：HTTP/1.1，头同对话请求（header()），请求体 {"metadata":{"ideType":"ANTIGRAVITY"}}
// （Options.LoadCodeAssistBody；执行器开通项目时发的也是它，登录时顺路认套餐）。错误回复不摘除这个号。
// 以前（v3-credits）这个请求还读 paidTier.availableCredits 的 AI 点数；用户 11-27 定点数不要了，现在只为认套餐发。
//
//	"currentTier":{"id":"free-tier","name":"Antigravity",…},"paidTier":{"id":"g1-ultra-tier","name":"Google AI Ultra",…}
//
// 照 CPA 管理网页 src/services/api/antigravitySubscription.ts 第 58–70 行 parseAntigravitySubscriptionSummary：paidTier 有 id
// 就用它，否则用 currentTier（sub2api backend/internal/pkg/antigravity/client.go 第 210–216 行一样）。paidTier 也可能是一个字符串
// （sub2api 同文件第 142–162 行 PaidTierInfo.UnmarshalJSON），当作 id。
// 显示名查选项 plans（official.yaml），表里没有时用回复里的 name，再没有用 id。
// 回复里没有订阅到期时刻（agy 1.5.16 样本的 currentTier、paidTier 只有 id、name、description、availableCredits 等），不读。

// tier 是 currentTier、paidTier。
type tier struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// UnmarshalJSON 也认写成字符串的 paidTier（只有 id）。
func (t *tier) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*t = tier{ID: s}
		return nil
	}
	type plain tier
	return json.Unmarshal(b, (*plain)(t))
}

// PlanName 从 loadCodeAssist 的回复体 b 认出套餐的显示名（见文件开头）。认不出时为空。
func PlanName(plans map[string]string, b []byte) string {
	var v struct {
		Current *tier `json:"currentTier"`
		Paid    *tier `json:"paidTier"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	t := v.Current
	if v.Paid != nil && v.Paid.ID != "" {
		t = v.Paid
	}
	if t == nil {
		return ""
	}
	for _, name := range []string{llm.PlanName(plans, t.ID), t.Name, t.ID} {
		if name != "" {
			return name
		}
	}
	return ""
}

// LoadCodeAssistBody 是 loadCodeAssist 的请求体（照样本）：{"metadata":{"ideType":…}}，ideType 是选项 agy.ide_type。
// 查套餐、执行器开通项目都发它。
func (o *Options) LoadCodeAssistBody() []byte {
	return append(jsonw.AppendQuoted([]byte(`{"metadata":{"ideType":`), o.Agy.IDEType), '}', '}')
}

// planRequest 组装查套餐的请求：POST {load_path}（和开通项目的 loadCodeAssist 同一个路径）。
func planRequest(o *Options, client plugin.Header) (*plugin.OutRequest, plugin.UpstreamReader[ir.Event]) {
	return &plugin.OutRequest{Transport: plugin.TransportHTTP, Method: "POST", Path: o.LoadPath,
		Header: header(o, client), Body: o.LoadCodeAssistBody(), TLS: o.TLS}, planReader{plans: o.Plans}
}

// planReader 读 loadCodeAssist 的回复：认出套餐交成计量。
type planReader struct {
	plans map[string]string // 套餐名表（选项 plans）
}

// ReadHead 见 plugin.UpstreamReader。
func (planReader) ReadHead(int, plugin.Header) plugin.Head { return plugin.Head{} }

// Feed 见 plugin.UpstreamReader。
func (r planReader) Feed(ev plugin.RawEvent, out *plugin.Step[ir.Event]) {
	out.Meter = llm.AppendPlan(out.Meter, PlanName(r.plans, ev.Frame))
	out.Flush = true
}

// Finish 见 plugin.UpstreamReader。
func (planReader) Finish(*plugin.Step[ir.Event]) bool { return true }

// Classify 见 plugin.UpstreamReader：只回错误，不摘除。
func (planReader) Classify(e *plugin.ErrReply) plugin.Verdict {
	info := parseError(e.Status, e.Body)
	return plugin.Verdict{Failure: plugin.Failure{Status: info.Status, Code: string(info.Type), Message: info.Message, Detail: info}}
}
