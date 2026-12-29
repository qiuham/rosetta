package llm

import (
	"strings"

	"rosetta/sdk/convert"
)

// 订阅套餐（名字暂定，v4-plans）。转换器从上游的回复里认出号的套餐（例 Max 20x、Pro 5x、Ultra），交成计量；
// 业务包按这里的写法认出来、记进数据库。核心只转交计量，不认这些名字。订阅到期时刻不在这里：存在凭据里（v4-cards）。
//
//	plan@<显示名>  值不用（写 1）
//
// 显示名由转换器按自己的套餐名表（转换器选项 plans，PlanName）定。例：{plan@Max 20x 1}、{plan@Pro 5x 1}。
const planPrefix = "plan@"

// ClassPlanQuery 是查套餐（名字暂定）：发官方客户端自己取账号资料的那个请求（例：Claude Code 启动时的 GET /api/oauth/profile）。
// 只有套餐不在查额度、查点数的回复里的转换器用它（Anthropic）。管理员点“查询额度”时和查额度一起发（app/probe.go）。
const ClassPlanQuery = "plan_query"

// AppendPlan 把套餐的显示名写成计量，接在 ms 后面。名字为空时不写。
func AppendPlan(ms []convert.Meter, name string) []convert.Meter {
	if name == "" {
		return ms
	}
	return append(ms, convert.Meter{Name: planPrefix + name, Value: 1})
}

// PlanOf 从计量里认出套餐的显示名；没有时第二个返回值是 false。几个时取最后一个。
func PlanOf(ms []convert.Meter) (string, bool) {
	name, ok := "", false
	for _, m := range ms {
		if n, found := strings.CutPrefix(m.Name, planPrefix); found && n != "" {
			name, ok = n, true
		}
	}
	return name, ok
}

// PlanName 按 keys 的先后查套餐名表 t（转换器选项 plans：上游的套餐编号 → 显示名），第一个查到的算。
// 编号去掉首尾空白、不分大小写（表里的键也一样）。都查不到时返回空串，由转换器决定退回什么（例：上游自己给的名字）。
// 例：t = {prolite: "Pro 5x"}，PlanName(t, "ProLite") = "Pro 5x"；PlanName(t, "claude_team.premium", "claude_team") 先查前一个。
func PlanName(t map[string]string, keys ...string) string {
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" {
			continue
		}
		if v, ok := t[k]; ok {
			return v
		}
		for tk, v := range t {
			if strings.EqualFold(strings.TrimSpace(tk), k) {
				return v
			}
		}
	}
	return ""
}
