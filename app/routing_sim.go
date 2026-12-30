package app

import (
	"context"
	"fmt"

	"rosetta/admin"
	"rosetta/core"
	"rosetta/sdk/convert"
)

// SimulateRouting 用当前生效的规则解释一个无会话请求。只读轮转和冷却状态，不占并发。
func (g *Gateway) SimulateRouting(ctx context.Context, input admin.RoutingInput) (admin.RoutingSimulation, error) {
	out := admin.RoutingSimulation{Model: input.Model, Warnings: []string{}, Candidates: []admin.RoutingCandidate{}}
	g.catchUp(g.Rosters.Current(ctx))
	t := g.entries.Load()
	nodes := t.nodes
	for _, e := range t.entries {
		if t.ops[e.Path] != "" || (input.Client != "" && input.Client != e.Client) {
			continue
		}
		plan, ok := t.view.Explain(e.Path, core.Caller{Harness: e.Client}, core.Inspect{RouteKey: input.Model, Client: convert.ClientInfo{Model: input.Model, Effort: input.Effort}})
		if !ok {
			continue
		}
		out.RouteKey, out.Client, out.Next = plan.Key, e.Client, plan.Next
		r := t.rules[plan.Route.ID]
		out.RuleID, out.RulePattern, out.Strategy, out.RebindOn, out.OnExhausted = r.ID, r.Pattern, plan.Route.Strategy, plan.Route.Session.RebindOn, r.OnExhausted
		for i, stage := range r.Stages {
			for j, target := range stage.Targets {
				if len(plan.Route.Stages[i].Targets[j].Nodes) == 0 {
					out.Warnings = append(out.Warnings, fmt.Sprintf("路由阶段 %d 的目标 %s 当前没有可用账号", i+1, target.TargetID))
				}
			}
		}
		for _, c := range plan.Candidates {
			n := nodes[c.Node]
			item := admin.RoutingCandidate{Account: c.Node, Platform: n.acct.Platform, Stage: c.Stage}
			if up, ok := n.scope.Resolve(plan.Key); ok && c.Skip != core.SkipKey {
				item.UpstreamModel = up
			}
			if c.Stage < len(r.Stages) {
				item.Target = &r.Stages[c.Stage].Targets[c.Target]
			}
			switch c.Skip {
			case core.SkipPaused:
				item.Reason = "账号已暂停"
			case core.SkipKey:
				item.Reason = "不支持该模型"
			case core.SkipNeed:
				item.Reason = "不支持这个操作"
			case core.SkipEjected:
				item.Reason = fmt.Sprintf("冷却中（%s %s 到 %s）", c.Kind, c.Reason, beijingTime(c.Until))
			default:
				limit := g.maxConcurrency(n.acct)
				if used := g.slots.inUse(slotKey{c.Node, c.Gen}); limit > 0 && used >= limit {
					item.Reason = fmt.Sprintf("并发已满（%d/%d）", used, limit)
					if c.Node == out.Next {
						out.Warnings = append(out.Warnings, "首个尝试账号 "+c.Node+" 并发已满，实际请求将等待或切换其他账号")
					}
				} else {
					item.Available = true
				}
			}
			out.Candidates = append(out.Candidates, item)
		}
		return out, nil
	}
	return out, fmt.Errorf("没有可模拟的客户端入口")
}
