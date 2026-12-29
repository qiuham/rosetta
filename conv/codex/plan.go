package codex

import (
	"encoding/json"

	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
)

// 订阅套餐（v4-plans，11-27）：查额度（wham/usage）时顺路认出号的套餐，交成计量（llm.AppendPlan）。不另发请求。
//
//   - 套餐编号：wham/usage 回复的 plan_type（样本 tui-unset/tool/side/012-wham_usage.resp.body 有这个字段；CPA 管理网页
//     features/quota/providers/codex 也从这里读）。回复里没有时用 id_token 的 https://api.openai.com/auth.chatgpt_plan_type
//     （执行器放进凭据的属性 AttrPlanType；CPA internal/auth/codex/jwt_parser.go 第 45 行）。回复里的优先：刚升级、id_token
//     还没换新的时候，回复里的是新的。
//   - 显示名：查选项 plans（套餐名表，official.yaml）；表里没有的编号原样显示。
//   - 订阅到期时刻不在这里：执行器从 id_token 读，存在凭据里（v4-cards）。

// AttrPlanType 是执行器（executor/openai）从 id_token（没有时 access_token）读出、放进凭据属性的套餐编号，例 pro。
const AttrPlanType = "plan_type"

// planName 定号的套餐显示名：reply 是回复里的 plan_type（可以为空），attrs 是凭据属性。都没有编号时为空。
func planName(o *Options, reply string, attrs convert.Attrs) string {
	raw := reply
	if raw == "" {
		raw = attrs[AttrPlanType]
	}
	return o.PlanOf(raw)
}

// PlanOf 是套餐编号 raw（例 pro）的显示名：查选项 plans，表里没有的原样返回；raw 为空时为空。
// 执行器（executor/openai）登录、刷新时按 id_token 的 chatgpt_plan_type 认套餐也用它。
func (o *Options) PlanOf(raw string) string {
	if raw == "" {
		return ""
	}
	if name := llm.PlanName(o.Plans, raw); name != "" {
		return name
	}
	return raw
}

// replyPlan 读 wham/usage 回复体里的 plan_type；没有时为空。
func replyPlan(b []byte) string {
	var v struct {
		PlanType string `json:"plan_type"`
	}
	if json.Unmarshal(b, &v) != nil {
		return ""
	}
	return v.PlanType
}
