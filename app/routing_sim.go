package app

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"rosetta/admin"
	"rosetta/pool"
	"rosetta/store"
)

// SimulateRouting 模拟一次模型路由：按规则匹配模型、展开平台/账号目标成账号顺序，并说明每个账号跳过原因。
func (g *Gateway) SimulateRouting(ctx context.Context, model string) (admin.RoutingSimulation, error) {
	rules, err := g.Store.RoutingRules(ctx)
	if err != nil {
		return admin.RoutingSimulation{}, err
	}
	accts, err := g.Store.Accounts(ctx)
	if err != nil {
		return admin.RoutingSimulation{}, err
	}
	out := admin.RoutingSimulation{Model: model, Warnings: []string{}, Candidates: []admin.RoutingCandidate{}}
	byID := make(map[string]store.Account, len(accts))
	for _, a := range accts {
		byID[a.ID] = a
	}
	ordered := routingRulesOrder(rules)
	var matched *store.RoutingRule
	for i := range ordered {
		if !ordered[i].Enabled {
			if routePatternMatch(ordered[i].Pattern, model) {
				out.Warnings = append(out.Warnings, fmt.Sprintf("规则 %s 已停用", ordered[i].Pattern))
			}
			continue
		}
		if routePatternMatch(ordered[i].Pattern, model) {
			matched = &ordered[i]
			break
		}
	}
	accounts := append([]store.Account(nil), accts...)
	sort.SliceStable(accounts, func(i, j int) bool { return accounts[i].ID < accounts[j].ID })
	tiers := map[string]int{}
	if matched != nil {
		out.RuleID, out.RulePattern, out.Fallback = matched.ID, matched.Pattern, matched.FallbackRest
		maxTier := -1
		for _, t := range matched.Targets {
			if t.Tier > maxTier {
				maxTier = t.Tier
			}
			switch t.Type {
			case store.RoutingPlatform:
				found := false
				for _, a := range accounts {
					if a.Platform == t.TargetID {
						found = true
						if old, ok := tiers[a.ID]; !ok || t.Tier < old {
							tiers[a.ID] = t.Tier
						}
					}
				}
				if !found {
					out.Warnings = append(out.Warnings, fmt.Sprintf("平台 %s 下没有账号", t.TargetID))
				}
			case store.RoutingAccount:
				if _, ok := byID[t.TargetID]; !ok {
					out.Warnings = append(out.Warnings, fmt.Sprintf("账号 %s 已不存在", t.TargetID))
					continue
				}
				if old, ok := tiers[t.TargetID]; !ok || t.Tier < old {
					tiers[t.TargetID] = t.Tier
				}
			}
		}
		if len(tiers) == 0 {
			out.Warnings = append(out.Warnings, "规则的目标都没有对应账号")
		}
		if matched.FallbackRest {
			next := maxTier + 1
			if maxTier < 0 {
				next = 0
			}
			for _, a := range accounts {
				if _, ok := tiers[a.ID]; !ok {
					tiers[a.ID] = next
				}
			}
		}
	} else {
		for _, a := range accounts {
			tiers[a.ID] = 0
		}
		if len(rules) > 0 {
			out.Warnings = append(out.Warnings, "没有规则匹配这个模型，按全部账号默认顺序")
		}
	}
	nodes := g.nodes.Load()
	cooling := map[string]pool.Cooldown{}
	g.Pool.Sync()
	now := g.now()
	for _, c := range g.Pool.Active() {
		if !c.Until.After(now) || (c.Model != "" && c.Model != model) {
			continue
		}
		if old, ok := cooling[c.Account]; !ok || (old.Model != "" && c.Model == "") {
			cooling[c.Account] = c
		}
	}
	var cands []admin.RoutingCandidate
	for _, a := range accounts {
		tier, ok := tiers[a.ID]
		if !ok {
			continue
		}
		cand := admin.RoutingCandidate{Account: a.ID, Platform: a.Platform, Tier: tier}
		biz := a.Business()
		info, present := nodeInfo{}, false
		if nodes != nil {
			info, present = (*nodes)[a.ID]
		}
		switch {
		case !a.Enabled && !a.Paused():
			cand.Reason = "账号已停用"
		case !a.Enabled && a.Paused():
			cand.Reason = "账号已暂停"
		case !present:
			cand.Reason = "账号当前不可用（配置或插件不对）"
		case !info.node.AcceptsFor(model, ""):
			cand.Reason = "不接这个模型"
		case cooling[a.ID].Account != "":
			c := cooling[a.ID]
			if c.Model != "" {
				cand.Reason = "模型冷却中（" + string(c.Reason) + " 到 " + c.Until.In(beijing).Format("15:04") + "）"
			} else {
				cand.Reason = "冷却中（" + string(c.Reason) + " 到 " + c.Until.In(beijing).Format("15:04") + "）"
			}
		default:
			if limit := g.maxConcurrency(biz); limit > 0 && g.slots.inUse(slotKey{a.ID, biz.Gen}) >= limit {
				cand.Reason = fmt.Sprintf("并发已满（%d/%d）", g.slots.inUse(slotKey{a.ID, biz.Gen}), limit)
			} else {
				cand.Available = true
			}
		}
		cands = append(cands, cand)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Tier != cands[j].Tier {
			return cands[i].Tier < cands[j].Tier
		}
		return cands[i].Account < cands[j].Account
	})
	out.Candidates = cands
	return out, nil
}

func routePatternMatch(pattern, model string) bool {
	if !strings.ContainsAny(pattern, "*?[\\") {
		return pattern == model
	}
	ok, err := path.Match(pattern, model)
	return err == nil && ok
}
