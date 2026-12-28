package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"sort"
	"strconv"
	"strings"

	"rosetta/store"
)

// routingRuleItem 是管理接口里的一条模型路由规则。targets 按 tier、seq 排好，tier 小的层先用。
type routingRuleItem struct {
	ID           int64               `json:"id"`
	Pattern      string              `json:"pattern"`
	Enabled      bool                `json:"enabled"`
	Strategy     string              `json:"strategy"`
	FallbackRest bool                `json:"fallback_rest"`
	SortOrder    int                 `json:"sort_order"`
	Note         string              `json:"note"`
	UpdatedAt    *string             `json:"updated_at"`
	Targets      []routingTargetItem `json:"targets"`
}

type routingTargetItem struct {
	Tier     int    `json:"tier"`
	Seq      int    `json:"seq"`
	Type     string `json:"type"`
	TargetID string `json:"target_id"`
	Weight   int    `json:"weight"`
}

type routingRulesBody struct {
	Rules []routingRuleItem `json:"rules"`
}

type routingRuleBody struct {
	Pattern      string              `json:"pattern"`
	Enabled      bool                `json:"enabled"`
	Strategy     string              `json:"strategy"`
	FallbackRest bool                `json:"fallback_rest"`
	SortOrder    int                 `json:"sort_order"`
	Note         string              `json:"note"`
	Targets      []routingTargetBody `json:"targets"`
}

type routingTargetBody struct {
	Tier     int    `json:"tier"`
	Type     string `json:"type"`
	TargetID string `json:"target_id"`
	Weight   int    `json:"weight"`
}

type routingReorderBody struct {
	IDs []int64 `json:"ids"`
}

type routingSimulateBody struct {
	Model string `json:"model"`
}

// RoutingSimulation 是 POST /api/routing/simulate 的结果：命中的规则和展开后的账号顺序，available 为假时 Reason 说原因。
type RoutingSimulation struct {
	Model       string             `json:"model"`
	RuleID      int64              `json:"rule_id,omitempty"`
	RulePattern string             `json:"rule_pattern,omitempty"`
	Fallback    bool               `json:"fallback_rest"`
	Candidates  []RoutingCandidate `json:"candidates"`
	Warnings    []string           `json:"warnings"`
}

type RoutingCandidate struct {
	Account   string `json:"account"`
	Platform  string `json:"platform"`
	Tier      int    `json:"tier"`
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

func routingItem(r store.RoutingRule) routingRuleItem {
	it := routingRuleItem{ID: r.ID, Pattern: r.Pattern, Enabled: r.Enabled, Strategy: r.Strategy, FallbackRest: r.FallbackRest,
		SortOrder: r.SortOrder, Note: r.Note, UpdatedAt: stamp(r.UpdatedAt), Targets: []routingTargetItem{}}
	for _, t := range r.Targets {
		it.Targets = append(it.Targets, routingTargetItem{Tier: t.Tier, Seq: t.Seq, Type: t.Type, TargetID: t.TargetID, Weight: t.Weight})
	}
	return it
}

func (a *Admin) routingRules(w http.ResponseWriter, r *http.Request) {
	rs, err := a.d.Store.RoutingRules(r.Context())
	if err != nil {
		a.storeError(w, "读取模型路由规则", err)
		return
	}
	out := routingRulesBody{Rules: make([]routingRuleItem, 0, len(rs))}
	for _, x := range rs {
		out.Rules = append(out.Rules, routingItem(x))
	}
	writeJSON(w, http.StatusOK, out)
}

// routingRuleRoutes 登记模型路由规则的增删改、重排。
func (a *Admin) routingRuleRoutes(api func(pattern string, h http.HandlerFunc)) {
	api("GET /api/routing/rules", a.routingRules)
	api("POST /api/routing/rules", a.addRoutingRule)
	api("PUT /api/routing/rules/{id}", a.updateRoutingRule)
	api("DELETE /api/routing/rules/{id}", a.deleteRoutingRule)
	api("POST /api/routing/rules/reorder", a.reorderRoutingRules)
	api("POST /api/routing/simulate", a.simulateRouting)
}

func (a *Admin) addRoutingRule(w http.ResponseWriter, r *http.Request) {
	var b routingRuleBody
	if !readBody(w, r, &b, `{"pattern", "enabled", "strategy", "fallback_rest", "sort_order", "note", "targets"}`) {
		return
	}
	rule, err := a.ruleFromBody(r.Context(), 0, b, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.d.Store.SaveRoutingRule(r.Context(), rule); err != nil {
		a.routingError(w, err)
		return
	}
	a.writeRoutingRules(w, r)
}

func (a *Admin) updateRoutingRule(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var b routingRuleBody
	if !readBody(w, r, &b, `{"pattern", "enabled", "strategy", "fallback_rest", "sort_order", "note", "targets"}`) {
		return
	}
	rule, err := a.ruleFromBody(r.Context(), id, b, !b.Enabled)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := a.d.Store.SaveRoutingRule(r.Context(), rule); err != nil {
		a.routingError(w, err)
		return
	}
	a.writeRoutingRules(w, r)
}

func (a *Admin) deleteRoutingRule(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if err := a.d.Store.DeleteRoutingRule(r.Context(), id); err != nil {
		a.routingError(w, err)
		return
	}
	a.writeRoutingRules(w, r)
}

func (a *Admin) reorderRoutingRules(w http.ResponseWriter, r *http.Request) {
	var b routingReorderBody
	if !readBody(w, r, &b, `{"ids"}`) {
		return
	}
	if len(b.IDs) == 0 {
		writeError(w, http.StatusBadRequest, "要写规则编号的顺序")
		return
	}
	cur, err := a.d.Store.RoutingRules(r.Context())
	if err != nil {
		a.storeError(w, "读取模型路由规则", err)
		return
	}
	if len(b.IDs) != len(cur) {
		writeError(w, http.StatusBadRequest, "要按全部路由规则编号写顺序")
		return
	}
	seen := map[int64]bool{}
	have := map[int64]bool{}
	for _, x := range cur {
		have[x.ID] = true
	}
	for _, id := range b.IDs {
		if !have[id] || seen[id] {
			writeError(w, http.StatusBadRequest, "路由规则编号重复或不存在")
			return
		}
		seen[id] = true
	}
	if err := a.d.Store.ReorderRoutingRules(r.Context(), b.IDs); err != nil {
		a.routingError(w, err)
		return
	}
	a.writeRoutingRules(w, r)
}

func (a *Admin) writeRoutingRules(w http.ResponseWriter, r *http.Request) {
	rs, err := a.d.Store.RoutingRules(r.Context())
	if err != nil {
		a.storeError(w, "读取模型路由规则", err)
		return
	}
	out := routingRulesBody{Rules: make([]routingRuleItem, 0, len(rs))}
	for _, x := range rs {
		out.Rules = append(out.Rules, routingItem(x))
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *Admin) routingError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "路由规则不存在")
	case errors.Is(err, store.ErrExists):
		writeError(w, http.StatusConflict, err.Error())
	default:
		a.storeError(w, "保存路由规则", err)
	}
}

func parseID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "路由规则编号要是正整数")
		return 0, false
	}
	return id, true
}

// ruleFromBody 查一条提交的路由规则：模式写法、目标引用和层号、不能把同一个号放在不同层。
func (a *Admin) ruleFromBody(ctx context.Context, id int64, b routingRuleBody, allowMissing bool) (*store.RoutingRule, error) {
	pattern := strings.TrimSpace(b.Pattern)
	if pattern == "" {
		return nil, errors.New("请填写模型匹配模式")
	}
	if _, err := path.Match(pattern, ""); err != nil {
		return nil, fmt.Errorf("模型匹配模式 %q 写法不对：%v", pattern, err)
	}
	strategy := cmpOr(b.Strategy, "round_robin")
	if strategy != "round_robin" {
		return nil, fmt.Errorf("路由策略 %q 不支持，目前只支持 round_robin", strategy)
	}
	if len(b.Targets) == 0 {
		return nil, errors.New("每一层至少要有一个目标（平台或账号）")
	}
	accts, err := a.d.Store.Accounts(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]store.Account, len(accts))
	platforms := map[string]bool{}
	if a.d.Platforms != nil {
		for _, p := range a.d.Platforms() {
			platforms[p.Name] = true
		}
	}
	for _, x := range accts {
		byID[x.ID] = x
		if x.Platform != "" {
			platforms[x.Platform] = true
		}
	}
	tiers := map[int]bool{}
	targets := make([]store.RoutingTarget, 0, len(b.Targets))
	seqs := map[int]int{}
	seenTargets := map[string]bool{}
	accountTier := map[string]int{}
	for _, t := range b.Targets {
		if t.Tier < 0 {
			return nil, errors.New("层号不能是负数")
		}
		if t.Type != store.RoutingPlatform && t.Type != store.RoutingAccount {
			return nil, fmt.Errorf("路由目标类型 %q 不认识，要写 platform 或 account", t.Type)
		}
		t.TargetID = strings.TrimSpace(t.TargetID)
		if t.TargetID == "" {
			return nil, errors.New("路由目标要写平台名或账号名")
		}
		if t.Weight < 0 {
			return nil, fmt.Errorf("目标 %s 的权重不能是负数", t.TargetID)
		}
		tk := targetKey(t.Type, t.TargetID)
		if seenTargets[tk] {
			return nil, fmt.Errorf("目标 %s %s 重复出现在规则里", t.Type, t.TargetID)
		}
		seenTargets[tk] = true
		var ids []string
		switch t.Type {
		case store.RoutingAccount:
			if _, ok := byID[t.TargetID]; !ok {
				if !allowMissing {
					return nil, fmt.Errorf("账号 %s 不存在", t.TargetID)
				}
			} else {
				ids = []string{t.TargetID}
			}
		case store.RoutingPlatform:
			if !platforms[t.TargetID] && !allowMissing {
				return nil, fmt.Errorf("平台 %s 不在平台目录里", t.TargetID)
			}
			for _, x := range accts {
				if x.Platform == t.TargetID {
					ids = append(ids, x.ID)
				}
			}
		}
		for _, aid := range ids {
			if old, ok := accountTier[aid]; ok && old == t.Tier {
				return nil, fmt.Errorf("账号 %s 在同一层重复出现", aid)
			} else if !ok || t.Tier < old {
				// 允许前一层写显式账号、后一层写它所在的平台（展开时取最小层，见 app.ruleTiers）。
				accountTier[aid] = t.Tier
			}
		}
		tiers[t.Tier] = true
		targets = append(targets, store.RoutingTarget{Tier: t.Tier, Seq: seqs[t.Tier], Type: t.Type, TargetID: t.TargetID, Weight: t.Weight})
		seqs[t.Tier]++
	}
	ordered := make([]int, 0, len(tiers))
	for t := range tiers {
		ordered = append(ordered, t)
	}
	sort.Ints(ordered)
	for i, t := range ordered {
		if i != t {
			return nil, fmt.Errorf("层号要从 0 连续排，不能跳过第 %d 层", i)
		}
	}
	sort.SliceStable(targets, func(i, j int) bool {
		if targets[i].Tier != targets[j].Tier {
			return targets[i].Tier < targets[j].Tier
		}
		return targets[i].Seq < targets[j].Seq
	})
	for i := range targets {
		if targets[i].Weight == 0 {
			targets[i].Weight = 1
		}
	}
	return &store.RoutingRule{ID: id, Pattern: pattern, Enabled: b.Enabled, Strategy: strategy, FallbackRest: b.FallbackRest,
		SortOrder: b.SortOrder, Note: strings.TrimSpace(b.Note), Targets: targets}, nil
}

func targetKey(typ, id string) string { return typ + "\x00" + id }

func cmpOr(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func (a *Admin) simulateRouting(w http.ResponseWriter, r *http.Request) {
	if a.d.SimulateRouting == nil {
		writeError(w, http.StatusNotFound, "不支持路由模拟")
		return
	}
	var b routingSimulateBody
	if !readBody(w, r, &b, `{"model"}`) {
		return
	}
	model := strings.TrimSpace(b.Model)
	if model == "" {
		writeError(w, http.StatusBadRequest, "请填写模型名")
		return
	}
	res, err := a.d.SimulateRouting(r.Context(), model)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if res.Candidates == nil {
		res.Candidates = []RoutingCandidate{}
	}
	if res.Warnings == nil {
		res.Warnings = []string{}
	}
	writeJSON(w, http.StatusOK, res)
}
