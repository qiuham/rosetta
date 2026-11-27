package codex_test

import (
	"testing"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// whamPlan 是 wham/usage 的合成回复：只有 plan_type（plan 为空时没有这个字段）。
func whamPlan(plan string) []byte {
	body := `{"rate_limit":null}`
	if plan != "" {
		body = `{"plan_type":"` + plan + `","rate_limit":null}`
	}
	return []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" + body)
}

// queryPlan 用选项 o、凭据属性 attrs 查一次额度，回复是 reply，返回认出的套餐（没有时第二个值是 false）。
func queryPlan(t *testing.T, o *codex.Options, attrs core.Attrs, reply []byte) (string, bool) {
	t.Helper()
	r := &coretest.Official[ir.Request, ir.Event]{Upstream: codex.Converter{}, Opts: o, Host: "chatgpt.com",
		Endpoint: core.Endpoint{BaseURL: "/backend-api/codex"}, Cred: core.Header{{Name: "Authorization", Value: "Bearer t"}},
		Attrs: attrs, Reply: reply}
	_, res, err := r.Side(t, core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassQuotaQuery})
	if err != nil || res.Status != 200 {
		t.Fatalf("Send：%d %v", res.Status, err)
	}
	return llm.PlanOf(res.Meter)
}

// TestPlanCodex：wham/usage 的 plan_type 按默认的套餐名表（official.yaml）认成显示名，各种倍数；回复没有时用 id_token 的
// （凭据属性）；回复的优先；表里没有的原样；选项能改名；都没有时不交。
func TestPlanCodex(t *testing.T) {
	d := codex.Defaults()
	for raw, want := range map[string]string{"plus": "Plus", "prolite": "Pro 5x", "pro": "Pro 20x", "PRO": "Pro 20x", "promax": "Pro 500",
		"team": "Team", "self_serve_business_prolite": "Business Premium", "free": "Free", "enterprise": "Enterprise", "weird_new": "weird_new"} {
		if got, ok := queryPlan(t, &d, nil, whamPlan(raw)); !ok || got != want {
			t.Errorf("plan_type %s：%q %v，要 %q", raw, got, ok, want)
		}
	}
	tok := core.Attrs{codex.AttrPlanType: "plus"}
	if got, _ := queryPlan(t, &d, tok, whamPlan("")); got != "Plus" {
		t.Errorf("回复没有 plan_type 时用 id_token 的：%q", got)
	}
	if got, _ := queryPlan(t, &d, tok, whamPlan("pro")); got != "Pro 20x" {
		t.Errorf("回复的优先（刚升级）：%q", got)
	}
	if _, ok := queryPlan(t, &d, nil, whamPlan("")); ok {
		t.Error("都没有时不交")
	}
	o := codex.Defaults()
	o.Plans["team"] = "Team 6.25x"
	if got, _ := queryPlan(t, &o, nil, whamPlan("team")); got != "Team 6.25x" {
		t.Errorf("选项改名：%q", got)
	}
	if d2 := codex.Defaults(); d2.Plans["team"] != "Team" {
		t.Error("改一份选项不能改到默认值")
	}
}
