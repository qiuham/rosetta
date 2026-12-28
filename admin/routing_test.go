package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"rosetta/store"
)

// TestRoutingRulesAPI：路由规则的增删改、校验、重排。
func TestRoutingRulesAPI(t *testing.T) {
	e := newEnv(t, nil)
	var list struct {
		Rules []struct {
			ID           int64  `json:"id"`
			Pattern      string `json:"pattern"`
			Enabled      bool   `json:"enabled"`
			FallbackRest bool   `json:"fallback_rest"`
			SortOrder    int    `json:"sort_order"`
			Targets      []struct {
				Tier     int    `json:"tier"`
				Seq      int    `json:"seq"`
				Type     string `json:"type"`
				TargetID string `json:"target_id"`
				Weight   int    `json:"weight"`
			} `json:"targets"`
		} `json:"rules"`
	}
	e.get("/api/routing/rules", &list)
	if len(list.Rules) != 0 {
		t.Fatalf("新库不该有路由规则：%+v", list.Rules)
	}
	body := `{"pattern":"gpt-*","enabled":true,"strategy":"round_robin","fallback_rest":false,"sort_order":0,"note":"先官方",
		"targets":[{"tier":0,"type":"account","target_id":"cx01","weight":2},{"tier":1,"type":"account","target_id":"cx02"}]}`
	code, b := e.do(http.MethodPost, "/api/routing/rules", e.admin, body)
	if code != http.StatusOK {
		t.Fatalf("新增规则：%d %s", code, b)
	}
	if err := json.Unmarshal([]byte(b), &list); err != nil || len(list.Rules) != 1 || list.Rules[0].Pattern != "gpt-*" ||
		len(list.Rules[0].Targets) != 2 || list.Rules[0].Targets[0].Weight != 2 || list.Rules[0].Targets[1].Weight != 1 {
		t.Fatalf("新增后的规则：%v %s", err, b)
	}
	id := list.Rules[0].ID
	if code, _ := e.do(http.MethodPost, "/api/routing/rules", e.admin, body); code != http.StatusConflict {
		t.Fatalf("模式重复应 409：%d", code)
	}
	for name, bad := range map[string]string{
		"没有目标":     `{"pattern":"x","enabled":true,"targets":[]}`,
		"账号不存在":    `{"pattern":"x","enabled":true,"targets":[{"tier":0,"type":"account","target_id":"nope"}]}`,
		"层号跳了":     `{"pattern":"x","enabled":true,"targets":[{"tier":0,"type":"account","target_id":"cx01"},{"tier":2,"type":"account","target_id":"cx02"}]}`,
		"策略不认识":    `{"pattern":"x","enabled":true,"strategy":"fill_first","targets":[{"tier":0,"type":"account","target_id":"cx01"}]}`,
		"同一个号两层":   `{"pattern":"x","enabled":true,"targets":[{"tier":0,"type":"account","target_id":"cx01"},{"tier":1,"type":"account","target_id":"cx01"}]}`,
		"同层平台账号重复": `{"pattern":"x","enabled":true,"targets":[{"tier":0,"type":"account","target_id":"cx01"},{"tier":0,"type":"platform","target_id":"openai"}]}`,
	} {
		if code, resp := e.do(http.MethodPost, "/api/routing/rules", e.admin, bad); code != http.StatusBadRequest {
			t.Errorf("%s 应 400：%d %s", name, code, resp)
		}
	}
	// 前一层显式账号、后一层它所在平台（兜底其余号）是常见配置，应允许。
	code, b = e.do(http.MethodPost, "/api/routing/rules", e.admin,
		`{"pattern":"claude-*","enabled":true,"strategy":"round_robin","sort_order":2,"targets":[{"tier":0,"type":"account","target_id":"cx01"},{"tier":1,"type":"platform","target_id":"openai"}]}`)
	if code != http.StatusOK {
		t.Fatalf("显式账号+后层平台：%d %s", code, b)
	}
	if err := json.Unmarshal([]byte(b), &list); err != nil || len(list.Rules) != 2 {
		t.Fatalf("两条规则（含显式+平台）：%s", b)
	}
	extraID := list.Rules[1].ID
	// 删掉这条，继续原测试的两条规则。
	if code, b := e.do(http.MethodDelete, "/api/routing/rules/"+itoa(extraID), e.admin, ""); code != http.StatusOK {
		t.Fatalf("删显式+平台规则：%d %s", code, b)
	}
	// 再加一条默认规则，重排。
	code, b = e.do(http.MethodPost, "/api/routing/rules", e.admin,
		`{"pattern":"*","enabled":true,"strategy":"round_robin","sort_order":1,"targets":[{"tier":0,"type":"platform","target_id":"openai"}]}`)
	if code != http.StatusOK {
		t.Fatalf("新增默认规则：%d %s", code, b)
	}
	if err := json.Unmarshal([]byte(b), &list); err != nil || len(list.Rules) != 2 {
		t.Fatalf("两条规则：%s", b)
	}
	other := list.Rules[1].ID
	if code, b := e.do(http.MethodPost, "/api/routing/rules/reorder", e.admin, `{"ids":[`+itoa(other)+`,`+itoa(id)+`]}`); code != http.StatusOK {
		t.Fatalf("重排：%d %s", code, b)
	}
	e.get("/api/routing/rules", &list)
	if list.Rules[0].ID != other || list.Rules[1].ID != id {
		t.Fatalf("重排后的顺序：%+v", list.Rules)
	}
	// 改一条：关掉并改目标。
	if code, b := e.do(http.MethodPut, "/api/routing/rules/"+itoa(id), e.admin,
		`{"pattern":"gpt-*","enabled":false,"strategy":"round_robin","fallback_rest":true,"sort_order":1,"targets":[{"tier":0,"type":"account","target_id":"cx02"}]}`); code != http.StatusOK {
		t.Fatalf("改规则：%d %s", code, b)
	}
	e.get("/api/routing/rules", &list)
	var got struct {
		Enabled      bool
		FallbackRest bool
		Targets      []struct{ TargetID string }
	}
	for _, x := range list.Rules {
		if x.ID == id {
			got.Enabled, got.FallbackRest = x.Enabled, x.FallbackRest
			for _, tg := range x.Targets {
				got.Targets = append(got.Targets, struct{ TargetID string }{tg.TargetID})
			}
		}
	}
	if got.Enabled || !got.FallbackRest || len(got.Targets) != 1 || got.Targets[0].TargetID != "cx02" {
		t.Fatalf("改后的规则：%+v", got)
	}
	// 模拟：按层列出候选和跳过原因（cx02 在种子里冷却中）。
	code, b = e.do(http.MethodPost, "/api/routing/simulate", e.admin, `{"model":"gpt-6.1-sol"}`)
	if code != http.StatusOK {
		t.Fatalf("路由模拟：%d %s", code, b)
	}
	var sim struct {
		RuleID      int64  `json:"rule_id"`
		RulePattern string `json:"rule_pattern"`
		Candidates  []struct {
			Account   string `json:"account"`
			Available bool   `json:"available"`
			Reason    string `json:"reason"`
		} `json:"candidates"`
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(b), &sim); err != nil || sim.RuleID != other || sim.RulePattern != "*" || len(sim.Candidates) != 2 ||
		sim.Candidates[0].Account != "cx01" || !sim.Candidates[0].Available ||
		sim.Candidates[1].Account != "cx02" || sim.Candidates[1].Available || !strings.Contains(sim.Candidates[1].Reason, "冷却") {
		t.Fatalf("模拟结果：%v %s", err, b)
	}
	if code, _ := e.do(http.MethodDelete, "/api/routing/rules/"+itoa(other), e.admin, ""); code != http.StatusOK {
		t.Fatalf("删规则：%d", code)
	}
	if code, _ := e.do(http.MethodDelete, "/api/routing/rules/"+itoa(other), e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("再删 404：%d", code)
	}
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// 规则里有已删账号的悬空目标时，停用规则不应因全量校验失败；重新启用才报错。
func TestRoutingRuleDisableWithDanglingAccount(t *testing.T) {
	e := newEnv(t, nil)
	rule := &store.RoutingRule{Pattern: "ghost-*", Enabled: true, Strategy: "round_robin",
		Targets: []store.RoutingTarget{{Tier: 0, Seq: 0, Type: store.RoutingAccount, TargetID: "ghost", Weight: 1}}}
	if err := e.st.SaveRoutingRule(context.Background(), rule); err != nil {
		t.Fatal(err)
	}
	bodyOff := `{"pattern":"ghost-*","enabled":false,"strategy":"round_robin","fallback_rest":false,"sort_order":0,"targets":[{"tier":0,"type":"account","target_id":"ghost","weight":1}]}`
	if code, b := e.do(http.MethodPut, "/api/routing/rules/"+itoa(rule.ID), e.admin, bodyOff); code != http.StatusOK {
		t.Fatalf("停用带悬空目标的规则：%d %s", code, b)
	}
	bodyOn := strings.Replace(bodyOff, `"enabled":false`, `"enabled":true`, 1)
	if code, _ := e.do(http.MethodPut, "/api/routing/rules/"+itoa(rule.ID), e.admin, bodyOn); code != http.StatusBadRequest {
		t.Fatalf("重新启用悬空目标规则应 400：%d", code)
	}
}
