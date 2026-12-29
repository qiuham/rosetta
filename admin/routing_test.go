package admin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rosetta/store"
)

// ruleJSON 是一条规则的正文；stages 是 stages 的 JSON，extra 是另加的字段（以逗号开头）。
func ruleJSON(pattern string, enabled bool, stages, extra string) string {
	return fmt.Sprintf(`{"pattern":%q,"enabled":%v,"stages":%s%s}`, pattern, enabled, stages, extra)
}

// order 是规则的“编号:模式”，按先后。
func order(b routingRulesBody) string {
	var out []string
	for i, r := range b.Rules {
		if i > 0 && r.Position <= b.Rules[i-1].Position {
			out = append(out, "!")
		}
		out = append(out, fmt.Sprintf("%d:%s", r.ID, r.Pattern))
	}
	return strings.Join(out, " ")
}

// 增删改、重排：新规则排最后；改规则不动先后；没写的权重是 1、on_exhausted 是 stop；策略留空表示用全局默认。
func TestRoutingRules(t *testing.T) {
	u := newUnit(t, unitYAML, nil)
	const path = "/api/routing/rules"
	var b routingRulesBody
	if raw := u.do(http.MethodGet, path, "", http.StatusOK, nil); strings.TrimSpace(raw) != `{"rules":[]}` {
		t.Fatalf("新库：%s", raw)
	}
	one := `[{"targets":[{"type":"platform","target_id":"p1","weight":3},{"type":"account","target_id":"a1"}]},{"targets":[{"type":"platform","target_id":"p2"}]}]`
	u.do(http.MethodPost, path, ruleJSON("gpt-*", true, one, `,"strategy":"weighted_round_robin","rebind_on":"never","on_exhausted":"fallback_all","note":" 备注 "`), http.StatusOK, &b)
	r := b.Rules[0]
	if got := fmt.Sprintf("%v %s %s %s %s %v", r.Stages, r.Strategy, r.RebindOn, r.OnExhausted, r.Note, r.UpdatedAt != nil); got !=
		"[{[{platform p1 3} {account a1 1}]} {[{platform p2 1}]}] weighted_round_robin never fallback_all 备注 true" {
		t.Fatalf("存下的规则：%s", got)
	}
	any1 := `[{"targets":[{"type":"platform","target_id":"p1"}]}]`
	u.do(http.MethodPost, path, ruleJSON("*", true, any1, ""), http.StatusOK, &b)
	u.do(http.MethodPost, path, ruleJSON("gpt-*", true, any1, ""), http.StatusConflict, nil)
	if x := b.Rules[1]; x.Strategy != "" || x.RebindOn != "" || x.OnExhausted != store.RoutingStop {
		t.Fatalf("默认值：%+v", x)
	}
	i1, i2 := b.Rules[0].ID, b.Rules[1].ID
	want := func(what, w string) {
		t.Helper()
		if got := order(b); got != w {
			t.Fatalf("%s：%s，要 %s", what, got, w)
		}
	}
	want("新增以后", fmt.Sprintf("%d:gpt-* %d:*", i1, i2))
	u.do(http.MethodPost, path+"/reorder", fmt.Sprintf(`{"ids":[%d,%d]}`, i2, i1), http.StatusOK, &b)
	want("重排以后", fmt.Sprintf("%d:* %d:gpt-*", i2, i1))
	if b.Rules[1].ShadowedBy != i2 {
		t.Fatal("重排后宽规则应遮挡 gpt-*", b)
	}
	u.do(http.MethodPut, fmt.Sprint(path, "/", i2), ruleJSON("claude-*", true, any1, ""), http.StatusOK, &b)
	want("改了不动先后", fmt.Sprintf("%d:claude-* %d:gpt-*", i2, i1))
	if b.Rules[1].ShadowedBy != 0 {
		t.Fatal("不相交的模式不遮挡", b)
	}
	for _, ids := range []string{`[]`, fmt.Sprintf(`[%d]`, i1), fmt.Sprintf(`[%d,%d]`, i1, i1), fmt.Sprintf(`[%d,999]`, i1)} {
		u.do(http.MethodPost, path+"/reorder", `{"ids":`+ids+`}`, http.StatusConflict, nil)
	}
	u.do(http.MethodGet, path, "", http.StatusOK, &b)
	want("重排不对时不变", fmt.Sprintf("%d:claude-* %d:gpt-*", i2, i1))
	u.do(http.MethodDelete, fmt.Sprint(path, "/", i2), "", http.StatusOK, &b)
	want("删了以后", fmt.Sprintf("%d:gpt-*", i1))
	u.do(http.MethodDelete, fmt.Sprint(path, "/", i2), "", http.StatusNotFound, nil)
	u.do(http.MethodPut, fmt.Sprint(path, "/", i2), ruleJSON("x", true, any1, ""), http.StatusNotFound, nil)
	u.do(http.MethodDelete, path+"/0", "", http.StatusBadRequest, nil)
}

// 写法检查：不对的回 400，不写库；同一个目标跨阶段出现不算错。
func TestRoutingRuleCheck(t *testing.T) {
	u := newUnit(t, unitYAML, nil)
	st := func(target string) string { return `[{"targets":[` + target + `]}]` }
	const a1 = `{"type":"account","target_id":"a1"}`
	for name, c := range map[string]struct{ body, want string }{
		"没有模式":     {ruleJSON(" ", true, st(a1), ""), "模式"},
		"通配写错":     {ruleJSON("a[", true, st(a1), ""), "a["},
		"没有阶段":     {ruleJSON("x", true, `[]`, ""), "阶段"},
		"空阶段":      {ruleJSON("x", true, `[{"targets":[]}]`, ""), "第 1 阶段"},
		"目标类型":     {ruleJSON("x", true, st(`{"type":"group","target_id":"a1"}`), ""), "group"},
		"没写目标":     {ruleJSON("x", true, st(`{"type":"account","target_id":""}`), ""), "目标"},
		"权重溢出":     {ruleJSON("x", true, st(`{"type":"account","target_id":"a1","weight":4294967296}`), ""), "权重"},
		"权重 0":     {ruleJSON("x", true, st(`{"type":"account","target_id":"a1","weight":0}`), ""), "正整数"},
		"权重负数":     {ruleJSON("x", true, st(`{"type":"account","target_id":"a1","weight":-1}`), ""), "正整数"},
		"同一阶段重复":   {ruleJSON("x", true, st(a1+","+a1), ""), "重复"},
		"账号不存在":    {ruleJSON("x", true, st(`{"type":"account","target_id":"nope"}`), ""), "账号 nope 不存在"},
		"平台不存在":    {ruleJSON("x", true, st(`{"type":"platform","target_id":"c1"}`), ""), "平台 c1 不存在"},
		"策略":       {ruleJSON("x", true, st(a1), `,"strategy":"random"`), "random"},
		"改绑":       {ruleJSON("x", true, st(a1), `,"rebind_on":"x"`), "改绑"},
		"候选用完后的做法": {ruleJSON("x", true, st(a1), `,"on_exhausted":"x"`), "候选用完"},
	} {
		if b := u.do(http.MethodPost, "/api/routing/rules", c.body, http.StatusBadRequest, nil); !strings.Contains(b, c.want) {
			t.Errorf("%s：%s，要含 %q", name, b, c.want)
		}
	}
	if rs, _ := u.st.RoutingRules(context.Background()); len(rs) != 0 {
		t.Fatalf("不对的不该写库：%+v", rs)
	}
	u.do(http.MethodPost, "/api/routing/rules", ruleJSON("x", true, `[{"targets":[`+a1+`]},{"targets":[{"type":"platform","target_id":"p1"},`+a1+`]}]`, ""), http.StatusOK, nil)
}

// 目标的号删了：规则还能停用、停用着能改，重新启用时才报错。
func TestRoutingRuleDangling(t *testing.T) {
	u := newUnit(t, unitYAML, nil)
	rule := &store.RoutingRule{Pattern: "ghost-*", Enabled: true, Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{{Type: store.RoutingAccount, TargetID: "ghost"}}}}}
	if err := u.st.SaveRoutingRule(context.Background(), rule); err != nil {
		t.Fatal(err)
	}
	path, stages := fmt.Sprint("/api/routing/rules/", rule.ID), `[{"targets":[{"type":"account","target_id":"ghost"}]}]`
	u.do(http.MethodPut, path, ruleJSON("ghost-*", false, stages, ""), http.StatusOK, nil)
	u.do(http.MethodPut, path, ruleJSON("ghost-*", true, stages, ""), http.StatusBadRequest, nil)
}

// 模拟：模型名去空白后交给组装根；没有候选时写空列表；没有目标的候选 target 是 null。
func TestSimulateRouting(t *testing.T) {
	var asked string
	var res RoutingSimulation
	var fail error
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.SimulateRouting = func(_ context.Context, input RoutingInput) (RoutingSimulation, error) {
			asked = input.Model
			return res, fail
		}
	})
	const path = "/api/routing/simulate"
	if b := u.do(http.MethodPost, path, `{"model":" m1 "}`, http.StatusOK, nil); asked != "m1" || !strings.Contains(b, `"candidates":[],"warnings":[]`) {
		t.Fatalf("空结果：%q %s", asked, b)
	}
	res = RoutingSimulation{Model: "m1", RuleID: 7, Strategy: store.RoutingFillFirst, Candidates: []RoutingCandidate{
		{Account: "a1", Platform: "p1", Target: &store.RoutingTarget{Type: store.RoutingPlatform, TargetID: "p1", Weight: 2}, Available: true},
		{Account: "a2", Platform: "p1", Stage: 1, Reason: "已停用"}}}
	var got struct{ Candidates []json.RawMessage }
	u.do(http.MethodPost, path, `{"model":"m1"}`, http.StatusOK, &got)
	if len(got.Candidates) != 2 || string(got.Candidates[0]) != `{"account":"a1","platform":"p1","stage":0,"target":{"type":"platform","target_id":"p1","weight":2},"available":true,"reason":""}` ||
		string(got.Candidates[1]) != `{"account":"a2","platform":"p1","stage":1,"target":null,"available":false,"reason":"已停用"}` {
		t.Fatalf("候选：%s", got.Candidates)
	}
	u.do(http.MethodPost, path, `{"model":" "}`, http.StatusBadRequest, nil)
	u.do(http.MethodPost, path, `{"model":"m1","client":"unknown"}`, http.StatusBadRequest, nil)
	fail = errors.New("test")
	u.do(http.MethodPost, path, `{"model":"m1"}`, http.StatusInternalServerError, nil)
	newUnit(t, unitYAML, nil).do(http.MethodPost, path, `{"model":"m1"}`, http.StatusNotFound, nil)
}

func TestShadowedBy(t *testing.T) {
	rules := []store.RoutingRule{{ID: 1, Pattern: "*"}, {ID: 2, Pattern: "gpt-?", Enabled: true}, {ID: 3, Pattern: "gpt-*", Enabled: true}}
	for pattern, want := range map[string]int64{"gpt-x": 2, "gpt-xx": 3, "gpt-4*": 3, "gpt-*/*": 0, "other": 0, "gpt-?*": 3} {
		if got := shadowedBy(rules, pattern); got != want {
			t.Errorf("%s: %d，要 %d", pattern, got, want)
		}
	}
}
