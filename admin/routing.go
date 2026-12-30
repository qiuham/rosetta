package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"rosetta/store"
)

// 模型路由规则的增删改、重排和模拟。规则按 position 从小到大匹配，首条匹配的启用规则生效（store.RoutingRule）。

// routingRuleItem 是接口里的一条规则。
type routingRuleItem struct {
	ShadowedBy int64                `json:"shadowed_by"` // 完全遮挡本条的最早启用规则 ID；0 表示未发现
	ID         int64                `json:"id"`
	Pattern    string               `json:"pattern"`
	Enabled    bool                 `json:"enabled"`
	Position   int                  `json:"position"` // 只读：新规则排最后，改先后用 reorder
	Stages     []store.RoutingStage `json:"stages"`
	// Strategy、RebindOn 为空串表示用全局默认。
	Strategy    string  `json:"strategy"`
	RebindOn    string  `json:"rebind_on"`
	OnExhausted string  `json:"on_exhausted"`
	Note        string  `json:"note"`
	UpdatedAt   *string `json:"updated_at"`
}

type routingRulesBody struct {
	Rules []routingRuleItem `json:"rules"`
}

// routingRuleBody 是新增、改写一条规则的正文（整条换）。例：{"pattern":"deepseek-*","enabled":true,
// "stages":[{"targets":[{"type":"platform","target_id":"deepseek","weight":3},{"type":"account","target_id":"mm01"}]}],
// "strategy":"weighted_round_robin","rebind_on":"","on_exhausted":"stop","note":""}。
type routingRuleBody struct {
	Pattern     string             `json:"pattern"`
	Enabled     bool               `json:"enabled"`
	Stages      []routingStageBody `json:"stages"`
	Strategy    string             `json:"strategy"`
	RebindOn    string             `json:"rebind_on"`
	OnExhausted string             `json:"on_exhausted"`
	Note        string             `json:"note"`
}

const routingRuleShape = `{"pattern", "enabled", "stages", "strategy", "rebind_on", "on_exhausted", "note"}`

type routingStageBody struct {
	Targets []routingTargetBody `json:"targets"`
}

type routingTargetBody struct {
	Type     string `json:"type"`
	TargetID string `json:"target_id"`
	Weight   *int   `json:"weight"` // 不写是 1；写了要是正整数（不想用的目标应当去掉，不靠权重 0）
}

// RoutingInput 是模拟请求；可指定客户端和请求的思考档位。
type RoutingInput struct {
	Model  string `json:"model"`
	Client string `json:"client"`
	Effort string `json:"reasoning_effort"`
}

// RoutingSimulation 是 POST /api/routing/simulate 的结果：命中的规则、生效的策略和候选账号的顺序。
// 没有规则命中时 RuleID 是 0，候选是默认计划的（全部账号）。
type RoutingSimulation struct {
	Client      string `json:"client"`
	RouteKey    string `json:"route_key"`
	Next        string `json:"next"` // 未绑定时按当前轮转和冷却选中的首个尝试（占用并发前）
	Model       string `json:"model"`
	RuleID      int64  `json:"rule_id"`
	RulePattern string `json:"rule_pattern"`
	// Strategy、RebindOn、OnExhausted 是生效的值（规则没写时是全局默认）。
	Strategy    string             `json:"strategy"`
	RebindOn    string             `json:"rebind_on"`
	OnExhausted string             `json:"on_exhausted"`
	Candidates  []RoutingCandidate `json:"candidates"`
	Warnings    []string           `json:"warnings"`
}

// RoutingCandidate 是一个候选账号；按阶段、目标、目标里的先后排。
type RoutingCandidate struct {
	UpstreamModel string `json:"upstream_model,omitempty"`
	Account       string `json:"account"`
	Platform      string `json:"platform"`
	Stage         int    `json:"stage"` // 第几阶段，从 0 起
	// Target 是它归哪个目标（带权重）；没有规则命中、或是 fallback_all 补的末阶段时是 null。
	Target    *store.RoutingTarget `json:"target"`
	Available bool                 `json:"available"`
	Reason    string               `json:"reason"` // 不可用的原因；可用时为空
}

func (a *Admin) routingRuleRoutes(api func(pattern string, h http.HandlerFunc)) {
	api("GET /api/routing/rules", a.routingRules)
	api("POST /api/routing/rules", a.addRoutingRule)
	api("PUT /api/routing/rules/{id}", a.updateRoutingRule)
	api("DELETE /api/routing/rules/{id}", a.deleteRoutingRule)
	api("POST /api/routing/rules/reorder", a.reorderRoutingRules)
	api("POST /api/routing/simulate", a.simulateRouting)
}

// routingRules 回全部规则，按先后。增删改、重排成功以后也回它。
func (a *Admin) routingRules(w http.ResponseWriter, r *http.Request) {
	rs, err := a.d.Store.RoutingRules(r.Context())
	if err != nil {
		a.storeError(w, "读取路由规则", err)
		return
	}
	out := routingRulesBody{Rules: make([]routingRuleItem, 0, len(rs))}
	for i, x := range rs {
		out.Rules = append(out.Rules, routingRuleItem{ShadowedBy: shadowedBy(rs[:i], x.Pattern), ID: x.ID, Pattern: x.Pattern, Enabled: x.Enabled, Position: x.Position, Stages: x.Stages,
			Strategy: x.Strategy, RebindOn: x.RebindOn, OnExhausted: x.OnExhausted, Note: x.Note, UpdatedAt: stamp(x.UpdatedAt)})
	}
	writeJSON(w, http.StatusOK, out)
}

// 对精确名直接使用路由的 glob 语义；对通配模式只在确定完全包含时提示，不能用一个样例猜测。
func shadowedBy(above []store.RoutingRule, pattern string) int64 {
	for _, r := range above {
		if !r.Enabled {
			continue
		}
		if !strings.ContainsAny(pattern, `*?[\`) {
			if ok, _ := path.Match(r.Pattern, pattern); ok {
				return r.ID
			}
			continue
		}
		prefix, ok := strings.CutSuffix(r.Pattern, "*")
		if ok && !strings.ContainsAny(prefix, `*?[\`) && strings.HasPrefix(pattern, prefix) && !strings.ContainsAny(pattern[len(prefix):], `/\[`) {
			return r.ID
		}
	}
	return 0
}

func (a *Admin) addRoutingRule(w http.ResponseWriter, r *http.Request) { a.saveRoutingRule(w, r, 0) }

func (a *Admin) updateRoutingRule(w http.ResponseWriter, r *http.Request) {
	if id, ok := ruleID(w, r); ok {
		a.saveRoutingRule(w, r, id)
	}
}

// saveRoutingRule 新增（id 为 0，排最后）或改写一条规则（先后不变）。
func (a *Admin) saveRoutingRule(w http.ResponseWriter, r *http.Request, id int64) {
	var b routingRuleBody
	if !readBody(w, r, &b, routingRuleShape) {
		return
	}
	rule, err := b.rule()
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if rule.Enabled { // 停用的规则允许目标已经不在：号删了以后还能改、能停用
		if err := a.checkTargets(r.Context(), rule); err != nil {
			a.reply(w, "读取账号", nil, err)
			return
		}
	}
	a.routingMu.Lock()
	defer a.routingMu.Unlock()
	cur, err := a.d.Store.RoutingRules(r.Context())
	if err != nil {
		a.storeError(w, "读取路由规则", err)
		return
	}
	rule.ID = id
	if id == 0 {
		if n := len(cur); n > 0 {
			rule.Position = cur[n-1].Position + 1
		}
	} else {
		i := slices.IndexFunc(cur, func(x store.RoutingRule) bool { return x.ID == id })
		if i < 0 {
			writeError(w, http.StatusNotFound, "路由规则不存在")
			return
		}
		rule.Position = cur[i].Position
	}
	if err := a.d.Store.SaveRoutingRule(r.Context(), rule); err != nil {
		a.storeError(w, "保存路由规则", err)
		return
	}
	a.routingRules(w, r)
}

func (a *Admin) deleteRoutingRule(w http.ResponseWriter, r *http.Request) {
	id, ok := ruleID(w, r)
	if !ok {
		return
	}
	if err := a.d.Store.DeleteRoutingRule(r.Context(), id); err != nil {
		a.storeError(w, "删除路由规则", err)
		return
	}
	a.routingRules(w, r)
}

// reorderRoutingRules 是 POST /api/routing/rules/reorder：{"ids": [...]} 要写全部规则的编号，按新的先后。
func (a *Admin) reorderRoutingRules(w http.ResponseWriter, r *http.Request) {
	var b struct {
		IDs []int64 `json:"ids"`
	}
	if !readBody(w, r, &b, `{"ids"}`) {
		return
	}
	a.routingMu.Lock()
	defer a.routingMu.Unlock()
	err := a.d.Store.ReorderRoutingRules(r.Context(), b.IDs)
	switch {
	case errors.Is(err, store.ErrNotFound): // 编号缺了、重复、不存在都是它：多半是别人刚增删过规则
		writeError(w, http.StatusConflict, "规则已变化，请刷新后重试")
	case err != nil:
		a.storeError(w, "调整路由规则顺序", err)
	default:
		a.routingRules(w, r)
	}
}

// ruleID 读地址里的规则编号；不是正整数时回 400。
func ruleID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "路由规则编号要是正整数")
		return 0, false
	}
	return id, true
}

// rule 把正文换成规则，查写法（store.RoutingRule.Normalize）、权重、同一阶段里重复的目标。
// 跨阶段的重复不算错：账号按首次出现的阶段算。
func (b routingRuleBody) rule() (*store.RoutingRule, error) {
	out := &store.RoutingRule{Pattern: b.Pattern, Enabled: b.Enabled, Strategy: b.Strategy, RebindOn: b.RebindOn,
		OnExhausted: b.OnExhausted, Note: strings.TrimSpace(b.Note)}
	for i, s := range b.Stages {
		var st store.RoutingStage
		for _, t := range s.Targets {
			x := store.RoutingTarget{Type: t.Type, TargetID: strings.TrimSpace(t.TargetID), Weight: 1}
			if t.Weight != nil {
				if x.Weight = *t.Weight; x.Weight <= 0 {
					return nil, fmt.Errorf("路由阶段 %d：路由目标 %s 的权重须为正整数，不能是 %d", i+1, x.TargetID, x.Weight)
				}
			}
			if slices.ContainsFunc(st.Targets, func(y store.RoutingTarget) bool { return y.Type == x.Type && y.TargetID == x.TargetID }) {
				return nil, fmt.Errorf("路由阶段 %d：路由目标 %s 重复", i+1, x.TargetID)
			}
			st.Targets = append(st.Targets, x)
		}
		out.Stages = append(out.Stages, st)
	}
	return out, out.Normalize()
}

// checkTargets 查规则的目标都在：平台要编进本程序，账号要在库里。
func (a *Admin) checkTargets(ctx context.Context, r *store.RoutingRule) error {
	accts, err := a.d.Store.Accounts(ctx)
	if err != nil {
		return err
	}
	for _, s := range r.Stages {
		for _, t := range s.Targets {
			if t.Type == store.RoutingPlatform {
				if _, ok := a.typeDoc(KindPlatform, t.TargetID); !ok {
					return badRequest("平台 " + t.TargetID + " 不存在")
				}
			} else if !slices.ContainsFunc(accts, func(x store.Account) bool { return x.ID == t.TargetID }) {
				return badRequest("账号 " + t.TargetID + " 不存在")
			}
		}
	}
	return nil
}

// simulateRouting 是 POST /api/routing/simulate：{"model": 客户端请求的模型名}（Deps.SimulateRouting）。
func (a *Admin) simulateRouting(w http.ResponseWriter, r *http.Request) {
	if a.d.SimulateRouting == nil {
		writeError(w, http.StatusNotFound, "不支持路由模拟")
		return
	}
	var b RoutingInput
	if !readBody(w, r, &b, `{"model"}`) {
		return
	}
	model := strings.TrimSpace(b.Model)
	if model == "" {
		writeError(w, http.StatusBadRequest, "请填写模型名")
		return
	}
	b.Model = model
	if b.Client != "" {
		if _, ok := a.typeDoc(KindClient, b.Client); !ok {
			writeError(w, http.StatusBadRequest, "不认识的客户端 "+b.Client)
			return
		}
	}
	res, err := a.d.SimulateRouting(r.Context(), b)
	if err != nil {
		a.storeError(w, "模拟路由", err)
		return
	}
	res.Candidates = append([]RoutingCandidate{}, res.Candidates...)
	res.Warnings = append([]string{}, res.Warnings...)
	writeJSON(w, http.StatusOK, res)
}
