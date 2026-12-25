package anthropic_test

import (
	"net/http"
	"os"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
)

// 第四关（v4-plans）：查套餐（类别 plan_query）发 GET /api/oauth/profile，和 Claude Code 2.1.331 历史样本
// tui-official/two-turn/side/004-oauth_profile 比：请求行、头的名字、值、顺序、大小写，0 差异。样本最后的 Connection: close 不比
// （同 credits_test.go）。没有私有样本时和下面照样本写的期望值比。

// profileWant 是照样本 004 写的期望值（令牌换成假的）。
const profileWant = "GET /api/oauth/profile HTTP/1.1\n" +
	"Accept: application/json, text/plain, */*\n" +
	"Content-Type: application/json\n" +
	"User-Agent: claude-code/2.1.358\n" +
	"Authorization: Bearer test\n" +
	"Cache-Control: no-cache\n" +
	"Accept-Encoding: gzip, compress, deflate, br\n" +
	"Host: api.anthropic.com\n"

// profileReply 是 /api/oauth/profile 的合成回复：字段照样本 004 的形状。
func profileReply(account, org string) string {
	return "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" +
		`{"account":{"uuid":"00000000-0000-4000-8000-000000000001",` + account + `},"organization":{"uuid":"` + testOrg + `",` + org + `}}`
}

// sendProfile 发一次查套餐，返回线上的请求和结果。o 为 nil 时用第 1 层默认值。
func sendProfile(t *testing.T, o *anthropic.SubOptions, reply string) (*testkit.Wire, core.SideResult) {
	t.Helper()
	now := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	r := runner(&now, o)
	defer r.Close()
	r.Reply = []byte(reply)
	w, res, err := r.Side(t, core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassPlanQuery, Caller: core.Caller{Name: "admin"}})
	if err != nil && res.Status == http.StatusOK {
		t.Fatalf("Send：%v", err)
	}
	return w, res
}

// TestOfficialProfile：请求和样本（没有时和期望值）0 差异；反例：多 anthropic-beta、User-Agent 写成 claude-cli 要报差异。
func TestOfficialProfile(t *testing.T) {
	w, res := sendProfile(t, nil, profileReply(`"has_claude_max":true,"has_claude_pro":false`, `"rate_limit_tier":"default_claude_max_20x"`))
	if res.Status != http.StatusOK {
		t.Fatalf("状态 %d", res.Status)
	}
	exp := want(t, profileWant, "")
	if raw, err := os.ReadFile(ccDir("tui-official", "two-turn", "side", "004-oauth_profile.req.headers")); err == nil {
		off, err := testkit.ParseHeaderFile(raw)
		if err != nil {
			t.Fatal(err)
		}
		off.Header = without(off.Header, "Connection")
		for i, f := range off.Header {
			if f.Name == "Authorization" {
				off.Header[i].Value = "Bearer test"
			}
		}
		exp = off
		t.Log("和样本 004-oauth_profile 比")
	}
	report(t, "oauth_profile", testkit.Compare(exp, w, testkit.Rules{}))
	beta := *w
	beta.Header = append(append(core.Header{}, w.Header...), core.Field{Name: "anthropic-beta", Value: "oauth-2025-04-20"})
	cli := *w
	cli.Header = append(core.Header{}, w.Header...)
	for i, f := range cli.Header {
		if f.Name == "User-Agent" {
			cli.Header[i].Value = "claude-cli/2.1.358 (external, cli)"
		}
	}
	for name, x := range map[string]*testkit.Wire{"多 anthropic-beta": &beta, "claude-cli 的 User-Agent": &cli} {
		if len(testkit.Compare(exp, x, testkit.Rules{})) == 0 {
			t.Errorf("%s：没报差异", name)
		}
	}
}

// without 去掉名字是 name 的头。
func without(h core.Header, name string) core.Header {
	var out core.Header
	for _, f := range h {
		if f.Name != name {
			out = append(out, f)
		}
	}
	return out
}

// TestPlanClaude：profile 回复按默认套餐名表认成显示名（各种倍数），照 CPA resolveClaudePlanType 的先后；认不出时不交；
// 错误回复不摘除号；选项能改名。
func TestPlanClaude(t *testing.T) {
	cases := []struct{ name, account, org, want string }{
		{"Max 20x", `"has_claude_max":true,"has_claude_pro":false`, `"organization_type":"claude_max","rate_limit_tier":"default_claude_max_20x"`, "Max 20x"},
		{"Max 5x", `"has_claude_max":true,"has_claude_pro":false`, `"organization_type":"claude_max","rate_limit_tier":"default_claude_max_5x"`, "Max 5x"},
		{"Max 不知倍数", `"has_claude_max":true,"has_claude_pro":false`, `"rate_limit_tier":"default_claude_ai"`, "Max"},
		{"Pro", `"has_claude_max":false,"has_claude_pro":true`, `"organization_type":"claude_pro","rate_limit_tier":"default_claude_ai"`, "Pro"},
		{"只有组织类型 Pro", ``, `"organization_type":"claude_pro"`, "Pro"},
		{"Free", `"has_claude_max":false,"has_claude_pro":false`, `"rate_limit_tier":"default_claude_ai"`, "Free"},
		// 样本 004 的样子：Team 高级座位（seat_tier team_tier_1），rate_limit_tier 是 max_5x，按 Team 认（CPA：Team 在前）
		{"Team 高级座位", `"has_claude_max":true,"has_claude_pro":false`,
			`"organization_type":"claude_team","rate_limit_tier":"default_claude_max_5x","seat_tier":"team_tier_1","subscription_status":"active"`, "Team 6.25x"},
		{"Team 标准座位", ``, `"organization_type":"claude_team","seat_tier":"team_standard","subscription_status":"active"`, "Team 1.25x"},
		{"Team 不认识的座位", ``, `"organization_type":"claude_team","seat_tier":"team_new","subscription_status":"active"`, "Team"},
		{"Team 没在订阅", `"has_claude_max":false,"has_claude_pro":false`, `"organization_type":"claude_team","subscription_status":"past_due"`, "Free"},
		{"Enterprise", ``, `"organization_type":"claude_enterprise","seat_tier":"enterprise_tier_1","subscription_status":"active"`, "Enterprise"},
	}
	for _, c := range cases {
		_, res := sendProfile(t, nil, profileReply(trim(c.account), c.org))
		if got, ok := llm.PlanOf(res.Meter); !ok || got != c.want {
			t.Errorf("%s：%q %v，要 %q", c.name, got, ok, c.want)
		}
	}
	_, res := sendProfile(t, nil, profileReply(`"email":"x"`, `"name":"n"`))
	if got, ok := llm.PlanOf(res.Meter); ok {
		t.Errorf("认不出时不交：%q", got)
	}
	_, res = sendProfile(t, nil, "HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n"+`{"type":"error","error":{"type":"permission_error","message":"scope"}}`)
	if res.Status != http.StatusForbidden || !res.Signal.EjectUntil.IsZero() {
		t.Errorf("403 不摘除：%d %+v", res.Status, res.Signal)
	}
	o := anthropic.SubDefaults()
	o.Plans["default_claude_max_20x"] = "Max 20 倍"
	_, res = sendProfile(t, &o, profileReply(`"has_claude_max":true`, `"rate_limit_tier":"default_claude_max_20x"`))
	if got, _ := llm.PlanOf(res.Meter); got != "Max 20 倍" {
		t.Errorf("选项改名：%q", got)
	}
	if d := anthropic.SubDefaults(); d.Plans["default_claude_max_20x"] != "Max 20x" {
		t.Error("改一份选项不能改到默认值")
	}
}

// trim 让空的 account 字段写法合法（profileReply 在前面加了逗号）。
func trim(account string) string {
	if account == "" {
		return `"email":"x"`
	}
	return account
}
