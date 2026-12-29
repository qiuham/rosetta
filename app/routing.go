package app

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"rosetta/account"
	"rosetta/config"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/store"
)

// 规则只编译一次。各入口共用同一条规则的候选和策略；数 token 额外要求节点支持转发。
func routesOf(cfg *config.Config, t *entryTable, rules []store.RoutingRule, nodes map[string]nodeInfo, accounts []account.Account) []core.Route {
	slices.SortStableFunc(rules, func(a, b store.RoutingRule) int { return cmp.Compare(a.Position, b.Position) })
	t.rules = map[string]store.RoutingRule{}

	var routes []core.Route
	for _, r := range append(rules, store.RoutingRule{Enabled: true, OnExhausted: store.RoutingFallbackAll}) {
		if !r.Enabled {
			continue
		}
		rt := core.Route{
			ID: strconv.FormatInt(r.ID, 10), Pool: poolName, Stages: ruleStages(r, accounts),
			Strategy: cmp.Or(r.Strategy, cfg.Strategy),
			Session:  core.SessionPolicy{RebindOn: cmp.Or(r.RebindOn, cfg.RebindOn), Affinity: cfg.SessionAffinity, TTL: cfg.SessionTTL},
		}
		t.rules[rt.ID] = r
		var expanders []llm.RouteKeyExpander
		for _, stage := range rt.Stages {
			for _, target := range stage.Targets {
				for _, id := range target.Nodes {
					n := nodes[id]
					if x, ok := n.node.Opts.(llm.RouteKeyExpander); ok && !n.acct.Paused {
						expanders = append(expanders, x)
					}
				}
			}
		}
		if len(expanders) > 0 {
			rt.Expand = routeKeys(expanders, nodes)
		}
		if strings.ContainsAny(r.Pattern, "*?[\\") {
			rt.Key.Glob = r.Pattern
		} else {
			rt.Key.Exact = r.Pattern
		}
		for _, e := range t.entries {
			entry := rt
			entry.EntryPath = e.Path
			if t.ops[e.Path] == llm.OpCountTokens {
				entry.Need = core.Attrs{"count": config.CountUpstream}
				entry.Attrs = entry.Need
				entry.Local = localCount(clientConvByName[e.Client].Client, nodes)
			}
			routes = append(routes, entry)
		}
	}
	return routes
}

// 先划归属再看可用性。暂停、冷却不改变目标权重或后续目标的成员。
func ruleStages(r store.RoutingRule, accounts []account.Account) []core.Stage {
	seen := map[string]bool{}
	stages := make([]core.Stage, 0, len(r.Stages)+1)
	for _, s := range r.Stages {
		var stage core.Stage
		for _, t := range s.Targets {
			target := core.StageTarget{Weight: uint32(max(1, t.Weight))}
			for _, a := range accounts {
				if seen[a.ID] {
					continue
				}
				if (t.Type == store.RoutingAccount && a.ID == t.TargetID) || (t.Type == store.RoutingPlatform && a.Platform == t.TargetID) {
					target.Nodes = append(target.Nodes, a.ID)
					seen[a.ID] = true
				}
			}
			stage.Targets = append(stage.Targets, target)
		}
		stages = append(stages, stage)
	}
	if r.OnExhausted == store.RoutingFallbackAll {
		var rest core.StageTarget
		rest.Weight = 1
		for _, a := range accounts {
			if !seen[a.ID] {
				rest.Nodes = append(rest.Nodes, a.ID)
			}
		}
		stages = append(stages, core.Stage{Fallback: r.ID != 0, Targets: []core.StageTarget{rest}})
	}
	return stages
}
