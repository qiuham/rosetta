package app

import (
	"sort"
	"strings"

	"rosetta/account"
	"rosetta/core"
	"rosetta/store"
)

// routeKeyMatch 把路由规则的模型匹配模式换成核心的 KeyMatch：没有通配符的是精确匹配，否则用 path.Match 式通配。
func routeKeyMatch(pattern string) core.KeyMatch {
	if strings.ContainsAny(pattern, "*?[\\") {
		return core.KeyMatch{Glob: pattern}
	}
	return core.KeyMatch{Exact: pattern}
}

// routingRulesOrder 按匹配的具体程度排规则：精确模型名在前，通配按字面字符多的在前，* 最后；一样的按 SortOrder、ID。
func routingRulesOrder(rules []store.RoutingRule) []store.RoutingRule {
	out := append([]store.RoutingRule(nil), rules...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ai, bi := isExactPattern(a.Pattern), isExactPattern(b.Pattern)
		if ai != bi {
			return ai
		}
		al, bl := literalLen(a.Pattern), literalLen(b.Pattern)
		if al != bl {
			return al > bl
		}
		if len(a.Pattern) != len(b.Pattern) {
			return len(a.Pattern) > len(b.Pattern)
		}
		if a.SortOrder != b.SortOrder {
			return a.SortOrder < b.SortOrder
		}
		return a.ID < b.ID
	})
	return out
}

func isExactPattern(p string) bool { return !strings.ContainsAny(p, "*?[\\") }

func literalLen(p string) int {
	n := 0
	for _, r := range p {
		if r != '*' && r != '?' && r != '[' && r != ']' && r != '\\' {
			n++
		}
	}
	return n
}

// ruleTiers 把规则展开成节点编号 → 层（和同层权重）：目标里的平台/账号找到对应节点，Tier 小的先。
// FallbackRest 为真时，把规则没点到的节点放在最后（最大层 + 1）。
func ruleTiers(r store.RoutingRule, nodes map[string]nodeInfo) (map[string]int, map[string]uint32) {
	tiers := map[string]int{}
	weights := map[string]uint32{}
	maxTier := -1
	targets := append([]store.RoutingTarget(nil), r.Targets...)
	sort.SliceStable(targets, func(i, j int) bool {
		if targets[i].Tier != targets[j].Tier {
			return targets[i].Tier < targets[j].Tier
		}
		return targets[i].Seq < targets[j].Seq
	})
	for _, t := range targets {
		if t.Tier > maxTier {
			maxTier = t.Tier
		}
		for id, n := range nodes {
			if n.acct.Paused || !matchesTarget(t, n.acct) {
				continue
			}
			if old, ok := tiers[id]; !ok || t.Tier < old {
				tiers[id] = t.Tier
				w := t.Weight
				if w <= 0 {
					w = 1
				}
				weights[id] = uint32(w)
			}
		}
	}
	if r.FallbackRest {
		restTier := maxTier + 1
		if maxTier < 0 {
			restTier = 0
		}
		for id, n := range nodes {
			if n.acct.Paused {
				continue
			}
			if _, ok := tiers[id]; !ok {
				tiers[id] = restTier
				weights[id] = 1
			}
		}
	}
	return tiers, weights
}

func matchesTarget(t store.RoutingTarget, a account.Account) bool {
	switch t.Type {
	case store.RoutingPlatform:
		return a.Platform == t.TargetID
	case store.RoutingAccount:
		return a.ID == t.TargetID
	}
	return false
}
