package anthropic_test

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"rosetta/conv/anthropic"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/opt"
	"rosetta/sdk/testkit"
)

// 第四关（v3-credits）：Claude 订阅号的查额度（GET /api/oauth/usage?cedar_ember=1&skip_spend=1）和用重置卡
// （POST /api/organizations/{组织}/reset_rate_limits）经转换器、核心（core.Server.Send）发出，和期望值逐项比（请求行、头的名字、
// 值、顺序、大小写、请求体），0 差异。
//
// 没有抓包样本：期望值原照 Claude Code 2.1.332 程序代码写（conv/anthropic credits.go 开头；版本号用 official.yaml 的 2.1.358），
// 头的顺序照同一个请求函数发的、有样本的请求（2.1.331 历史样本 p-unset/plain/side/030-organizations_metrics_enabled 等）。样本里最后的 Connection: close 不比
// （核心的传输不写 close，见 credits.go）。连接层没比（没有这两个请求的连接样本；用和对话请求同一份 TLS 档案）。

const testOrg = "00000000-0000-4000-8000-0000000000c3" // 假的组织编号

// usageWant 是查额度的期望值（照程序代码）。
const usageWant = "GET /api/oauth/usage?cedar_ember=1&skip_spend=1 HTTP/1.1\n" +
	"Accept: application/json, text/plain, */*\n" +
	"Content-Type: application/json\n" +
	"User-Agent: claude-cli/2.1.358 (external, cli)\n" +
	"Authorization: Bearer test\n" +
	"anthropic-beta: oauth-2025-04-20\n" +
	"Accept-Encoding: gzip, compress, deflate, br\n" +
	"Host: api.anthropic.com\n"

// claimWant 是用卡的期望值（照程序代码）：卡 grant_x，这次的编号 0b6c…（UUID）。
const claimBody = `{"program":"cedar_ember","grant_id":"grant_x","request_id":"0b6c6f2e-4d1a-4c55-9f3e-2a7d8b9c0e11"}`

var claimWant = "POST /api/organizations/" + testOrg + "/reset_rate_limits HTTP/1.1\n" +
	"Accept: application/json, text/plain, */*\n" +
	"Content-Type: application/json\n" +
	"User-Agent: claude-cli/2.1.358 (external, cli)\n" +
	"Authorization: Bearer test\n" +
	"anthropic-beta: oauth-2025-04-20\n" +
	"Content-Length: " + strconv.Itoa(len(claimBody)) + "\n" +
	"Accept-Encoding: gzip, compress, deflate, br\n" +
	"Host: api.anthropic.com\n"

// usageReply 是 /api/oauth/usage 的回复（形状照程序里的 zod 定义，值是编的）：5 小时 37%、7 天 22%、Opus 50%；
// 3 张卡：grant_b（下一张，12-10 到期）、grant_a（2 次，12-03 到期）、停用的 grant_p、用完的 grant_z、写坏的一张。
const usageReply = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" +
	`{"five_hour":{"utilization":37,"resets_at":"2026-11-24T14:20:00+00:00"},"seven_day":{"utilization":22,"resets_at":null},` +
	`"seven_day_opus":{"utilization":50,"resets_at":"2026-11-30T00:00:00Z"},"seven_day_sonnet":null,"extra_usage":{"is_enabled":false},` +
	`"cedar_ember":{"eligible":true,"ineligible_reason":null,"at_limit":false,"grants":[` +
	`{"id":"grant_a","label":"Reset","resets_total":2,"resets_left":2,"starts_at":null,"ends_at":"2026-12-03T00:00:00Z","clears":["five_hour"],"paused":false},` +
	`{"id":"grant_p","resets_left":1,"ends_at":"2026-12-01T00:00:00Z","clears":["five_hour"],"paused":true},` +
	`{"id":"grant_z","resets_left":0,"ends_at":"2026-12-01T00:00:00Z","clears":["five_hour"]},` +
	`{"id":"BAD ID","resets_left":1},` +
	`{"id":"grant_b","resets_left":1,"ends_at":"2026-12-10T00:00:00Z","clears":["seven_day"]}],` +
	`"next_grant_id":"grant_b","weekly_resets_at":null,"cooldown_until":null}}`

func want(t *testing.T, text string, body string) *testkit.Wire {
	t.Helper()
	w, err := testkit.ParseHeaderFile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	w.Body = []byte(body)
	return w
}

// sendAccount 发一次查额度（use 为假）或用卡，返回线上的请求和结果。o 为 nil 时用第 1 层默认值。
func sendAccount(t *testing.T, o *anthropic.SubOptions, use bool, reply string, attrs core.Attrs) (*testkit.Wire, core.SideResult, error) {
	t.Helper()
	now := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	r := runner(&now, o)
	defer r.Close()
	r.Attrs[anthropic.AttrOrgUUID] = testOrg
	r.Reply = []byte(reply)
	side := core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassQuotaQuery, Caller: core.Caller{Name: "admin"}}
	if use {
		side.Class, side.Attrs = llm.ClassCardUse, attrs
	}
	return r.Side(t, side)
}

var claimAttrs = core.Attrs{llm.AttrCardID: "grant_x", llm.AttrUseID: "0b6c6f2e-4d1a-4c55-9f3e-2a7d8b9c0e11"}

// TestOfficialOAuthUsage：查额度的请求和期望值 0 差异；回复里读出 5 小时、7 天、Opus 三个窗口，能用的两张卡（下一张排第一）。
func TestOfficialOAuthUsage(t *testing.T) {
	w, res, err := sendAccount(t, nil, false, usageReply, nil)
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("Send：%d %v", res.Status, err)
	}
	report(t, "oauth_usage", testkit.Compare(want(t, usageWant, ""), w, testkit.Rules{}))
	got := llm.Quotas(res.Meter)
	wantQ := []llm.QuotaWindow{{Minutes: 300, UsedPercent: 37, ResetAt: 1795530000}, {Minutes: 10080, UsedPercent: 22},
		{Scope: "Opus", Minutes: 10080, UsedPercent: 50, ResetAt: 1795996800}}
	if !slices.Equal(got, wantQ) {
		t.Errorf("窗口：%+v", got)
	}
	cards, said := llm.Cards(res.Meter)
	wantC := []llm.Card{{ID: "grant_b", Left: 1, ExpiresAt: 1796860800}, {ID: "grant_a", Left: 2, ExpiresAt: 1796256000}}
	if !said || !slices.Equal(cards, wantC) {
		t.Errorf("卡：%v %+v", said, cards)
	}
	// 没有 cedar_ember：说了 0 张
	_, res, _ = sendAccount(t, nil, false, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n"+`{"five_hour":null,"cedar_ember":null}`, nil)
	if cards, said := llm.Cards(res.Meter); !said || len(cards) != 0 {
		t.Errorf("没有卡：%v %+v", said, cards)
	}
}

// TestOfficialCardClaim：用卡的请求和期望值 0 差异；6 种结果原样读出，认不出的算 unavailable，读不懂的不交结果。
func TestOfficialCardClaim(t *testing.T) {
	for _, r := range append(slices.Clone(llm.UseResults), "brand_new") {
		w, res, err := sendAccount(t, nil, true, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n"+`{"result":"`+r+`","resets_left":1,"cleared":["five_hour"]}`, claimAttrs)
		if err != nil || res.Status != http.StatusOK {
			t.Fatalf("%s：Send %d %v", r, res.Status, err)
		}
		report(t, "reset_rate_limits", testkit.Compare(want(t, claimWant, claimBody), w, testkit.Rules{}))
		if string(w.Body) != claimBody {
			t.Errorf("请求体逐字节：%s", w.Body)
		}
		wantR := r
		if r == "brand_new" {
			wantR = llm.UseUnavailable
		}
		if got := llm.UseResult(res.Meter); got != wantR {
			t.Errorf("%s：读出 %q", r, got)
		}
	}
	_, res, _ := sendAccount(t, nil, true, "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\nnot json", claimAttrs)
	if got := llm.UseResult(res.Meter); got != "" {
		t.Errorf("读不懂的回复：%q", got)
	}
	// 上游的错误不摘除（不给信号）
	_, res, err := sendAccount(t, nil, true, "HTTP/1.1 429 Too Many Requests\r\nConnection: close\r\n\r\n"+`{"type":"error","error":{"type":"rate_limit_error","message":"slow"}}`, claimAttrs)
	if err == nil || res.Status != 429 || !res.Signal.EjectUntil.IsZero() || res.Signal.Then != 0 {
		t.Errorf("429：%d %v %+v", res.Status, err, res.Signal)
	}
}

// TestOfficialCardClaimRefuses：编号写法不对、没有组织编号时不发（Build 报错）。
func TestOfficialCardClaimRefuses(t *testing.T) {
	now := time.Date(2026, 11, 27, 8, 0, 0, 0, time.UTC)
	for name, attrs := range map[string]core.Attrs{
		"卡编号有大写":  {llm.AttrCardID: "Grant_X", llm.AttrUseID: "u1"},
		"这次的编号太长": {llm.AttrCardID: "g1", llm.AttrUseID: strings.Repeat("a", 65)},
		"没有编号":    {},
	} {
		a := &core.Attempt{Node: "n1", NodeAttrs: core.Attrs{anthropic.AttrOrgUUID: testOrg}, RouteAttrs: attrs, Class: llm.ClassCardUse, Now: now}
		if _, _, err := (anthropic.Sub{}).Build(core.MidInput[ir.Request](&core.Req{}, &ir.Request{}), a); err == nil {
			t.Errorf("%s：要不发", name)
		}
	}
	a := &core.Attempt{Node: "n1", NodeAttrs: core.Attrs{}, RouteAttrs: claimAttrs, Class: llm.ClassCardUse, Now: now}
	if _, _, err := (anthropic.Sub{}).Build(core.MidInput[ir.Request](&core.Req{}, &ir.Request{}), a); err == nil {
		t.Error("没有组织编号：要不发")
	}
}

// TestOfficialCardCatches：反例。多发 cca 的 x-app、少 anthropic-beta、换 User-Agent、请求体换字段先后，都要报差异。
func TestOfficialCardCatches(t *testing.T) {
	o := anthropic.SubDefaults()
	o.Headers = []opt.Header{{Name: "x-app", Value: "cli"}}
	w, _, _ := sendAccount(t, &o, false, usageReply, nil)
	if len(testkit.Compare(want(t, usageWant, ""), w, testkit.Rules{})) == 0 {
		t.Error("多发 x-app：没报差异")
	}
	o = anthropic.SubDefaults()
	o.ClientVersion = "2.1.300"
	w, _, _ = sendAccount(t, &o, true, "", claimAttrs)
	if len(testkit.Compare(want(t, claimWant, claimBody), w, testkit.Rules{})) == 0 {
		t.Error("换 User-Agent：没报差异")
	}
	w, _, _ = sendAccount(t, nil, true, "", claimAttrs)
	less := *w
	less.Header = slices.DeleteFunc(slices.Clone(w.Header), func(f core.Field) bool { return strings.EqualFold(f.Name, "anthropic-beta") })
	moved := *w
	moved.Body = []byte(`{"grant_id":"grant_x","program":"cedar_ember","request_id":"0b6c6f2e-4d1a-4c55-9f3e-2a7d8b9c0e11"}`)
	for name, x := range map[string]*testkit.Wire{"少 anthropic-beta": &less, "请求体换先后": &moved} {
		if len(testkit.Compare(want(t, claimWant, claimBody), x, testkit.Rules{})) == 0 {
			t.Errorf("%s：没报差异", name)
		}
	}
}
