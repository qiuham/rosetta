package codex_test

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/core/coretest"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/testkit"
)

// 第四关（v3-credits）：
//   - 查卡 GET /backend-api/wham/rate-limit-reset-credits 和交互式 Codex 0.172.0 的样本（tui-unset、tui-openai 的 side/*-wham_rate-limit-reset-credits，
//     共 4 个）比：请求行、头的名字和值（HTTP/2 不比顺序）、没有请求体，0 差异；cookie 不比（同查额度）。回复照样本的形状读出卡。
//   - 用卡 POST /backend-api/wham/rate-limit-reset-credits/consume 没有抓包样本：期望值照 codex 0.172.0 程序字符串写
//     （conv/codex credits.go 开头）：头同查卡加 content-type，体 {"credit_id","redeem_request_id"}。

// creditsReply 是查卡的回复：形状照样本 side/004（值是编的）：两张能用的、一张用过的、一张套餐不支持的。
const creditsReply = "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" +
	`{"credits":[` +
	`{"id":"cr_b","reset_type":"codex_rate_limits","is_supported_by_plan":true,"status":"available","granted_at":"2026-11-12T22:29:08.063080Z","expires_at":"2026-12-12T22:29:08.063080Z","redeem_started_at":null,"redeemed_at":null},` +
	`{"id":"cr_a","reset_type":"codex_rate_limits","is_supported_by_plan":true,"status":"available","granted_at":"2026-10-31T20:01:40.126491Z","expires_at":"2026-11-30T20:01:40.126491Z","redeem_started_at":null,"redeemed_at":null},` +
	`{"id":"cr_used","status":"redeemed","is_supported_by_plan":true,"expires_at":"2026-11-30T00:00:00Z"},` +
	`{"id":"cr_plan","status":"available","is_supported_by_plan":false,"expires_at":"2026-11-29T00:00:00Z"}],` +
	`"available_count":2,"total_earned_count":0,"immediate_reset_purchase_eligible":false,"history_enabled":true}`

func creditSamples(t *testing.T) []*testkit.Wire {
	t.Helper()
	var hs []string
	for _, set := range []string{"tui-unset", "tui-openai"} {
		m, _ := filepath.Glob(filepath.Join(sampleDir(set), "*", "side", "*-wham_rate-limit-reset-credits.req.headers"))
		hs = append(hs, m...)
	}
	if len(hs) == 0 {
		t.Skip("没有官方样本 wham_rate-limit-reset-credits：第四关没验证")
	}
	var out []*testkit.Wire
	for _, h := range hs {
		raw, err := os.ReadFile(h)
		if err != nil {
			t.Fatal(err)
		}
		w, err := testkit.ParseHeaderFile(raw)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, w)
	}
	return out
}

// sendCredit 用选项 o 发一次查卡（attrs 为 nil）或用卡。凭据用 off 里的值（打了码）。
func sendCredit(t *testing.T, off *testkit.Wire, o *codex.Options, reply string, attrs core.Attrs) (*testkit.Wire, core.SideResult, error) {
	t.Helper()
	start := time.Date(2026, 11, 27, 3, 30, 0, 0, time.UTC)
	r := &coretest.Official[ir.Request, ir.Event]{Upstream: codex.Converter{}, Opts: o,
		Host: "chatgpt.com", Endpoint: core.Endpoint{BaseURL: "/backend-api/codex"},
		Cred: core.Header{{Name: "Authorization", Value: off.Header.Get("authorization")},
			{Name: "Chatgpt-Account-Id", Value: off.Header.Get("chatgpt-account-id")}},
		Reply: []byte(reply), Now: func() time.Time { return start }, NewID: func() string { return "req0123456789abc" }}
	side := core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassCardQuery, Caller: core.Caller{Name: "admin"}}
	if attrs != nil {
		side.Class, side.Attrs = llm.ClassCardUse, attrs
	}
	return r.Side(t, side)
}

// TestOfficialResetCredits：4 个样本 0 差异；读出两张能用的卡，按到期早晚排；用过的、套餐不支持的不算。
func TestOfficialResetCredits(t *testing.T) {
	offs := creditSamples(t)
	for i, off := range offs {
		w, res, err := sendCredit(t, off, sampleOpts(), creditsReply, nil)
		if err != nil || res.Status != 200 {
			t.Fatalf("Send：%d %v", res.Status, err)
		}
		report(t, "reset-credits#"+string(rune('1'+i)), testkit.Compare(off, w, quotaRules))
		cards, said := llm.Cards(res.Meter)
		want := []llm.Card{{ID: "cr_a", Left: 1, ExpiresAt: 1796068900}, {ID: "cr_b", Left: 1, ExpiresAt: 1797114548}}
		if !said || !slices.Equal(cards, want) {
			t.Fatalf("卡：%v %+v", said, cards)
		}
	}
	t.Logf("比了 %d 个样本", len(offs))
	// 反例：多一个 luna-reserve 头（wham/usage 才有）、少 chatgpt-account-id，要报差异
	w, _, _ := sendCredit(t, offs[0], sampleOpts(), creditsReply, nil)
	more := *w
	more.Header = append(slices.Clone(w.Header), core.Field{Name: "x-openai-codex-luna-reserve", Value: "1"})
	less := *w
	less.Header = slicesDelete(w.Header, "chatgpt-account-id")
	for name, x := range map[string]*testkit.Wire{"多 luna-reserve": &more, "少 chatgpt-account-id": &less} {
		if len(testkit.Compare(offs[0], x, quotaRules)) == 0 {
			t.Errorf("%s：没报差异", name)
		}
	}
}

// consumeWant 是用卡的期望值（照程序字符串；HTTP/2，头不比顺序）。
const consumeBody = `{"credit_id":"cr_a","redeem_request_id":"0b6c6f2e-4d1a-4c55-9f3e-2a7d8b9c0e11"}`

// TestOfficialConsume：用卡的请求和期望值 0 差异；code 对成 6 种结果；读不懂的不交；错误不摘除。
func TestOfficialConsume(t *testing.T) {
	off := creditSamples(t)[0]
	exp := &testkit.Wire{Line: "POST /backend-api/wham/rate-limit-reset-credits/consume HTTP/2.0", Body: []byte(consumeBody)}
	for _, f := range off.Header {
		exp.Header = append(exp.Header, f)
		if f.Name == "chatgpt-account-id" {
			exp.Header = append(exp.Header, core.Field{Name: "content-type", Value: "application/json"})
		}
	}
	exp.Header = append(exp.Header, core.Field{Name: "content-length", Value: strconv.Itoa(len(consumeBody))})
	attrs := core.Attrs{llm.AttrCardID: "cr_a", llm.AttrUseID: "0b6c6f2e-4d1a-4c55-9f3e-2a7d8b9c0e11"}
	for code, want := range map[string]string{"reset": llm.UseReset, "already_redeemed": llm.UseAlreadyUsed,
		"nothing_to_reset": llm.UseNotLimited, "something_else": llm.UseUnavailable} {
		w, res, err := sendCredit(t, off, sampleOpts(), "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n"+
			`{"code":"`+code+`","credit":{"id":"cr_a","status":"redeemed"},"windows_reset":2}`, attrs)
		if err != nil || res.Status != 200 {
			t.Fatalf("Send：%d %v", res.Status, err)
		}
		report(t, "consume", testkit.Compare(exp, w, quotaRules))
		if string(w.Body) != consumeBody {
			t.Errorf("请求体逐字节：%s", w.Body)
		}
		if got := llm.UseResult(res.Meter); got != want {
			t.Errorf("%s：读出 %q", code, got)
		}
	}
	_, res, _ := sendCredit(t, off, sampleOpts(), "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n{}", attrs)
	if got := llm.UseResult(res.Meter); got != "" {
		t.Errorf("没有 code：%q", got)
	}
	_, res, err := sendCredit(t, off, sampleOpts(), "HTTP/1.1 429 Too Many Requests\r\nConnection: close\r\n\r\n"+
		`{"error":{"type":"usage_limit_reached","message":"limit"}}`, attrs)
	if err == nil || res.Status != 429 || !res.Signal.EjectUntil.IsZero() || res.Signal.Then != 0 {
		t.Errorf("429：%d %v %+v", res.Status, err, res.Signal)
	}
	// 反例：体只带 redeem_request_id（CPA 管理网页的写法）要报差异
	w, _, _ := sendCredit(t, off, sampleOpts(), "", attrs)
	cpa := *w
	cpa.Body = []byte(`{"redeem_request_id":"0b6c6f2e-4d1a-4c55-9f3e-2a7d8b9c0e11"}`)
	if len(testkit.Compare(exp, &cpa, quotaRules)) == 0 {
		t.Error("只带 redeem_request_id：没报差异")
	}
}

// TestNoCreditsBalance：点数余额用户 11-27 定不要了：wham/usage 回复里有 credits 也不交计量（只有窗口、套餐）。
func TestNoCreditsBalance(t *testing.T) {
	off := whamSamples(t)[0]
	d := codex.Defaults()
	r := &coretest.Official[ir.Request, ir.Event]{Upstream: codex.Converter{}, Opts: &d, Host: "chatgpt.com",
		Endpoint: core.Endpoint{BaseURL: "/backend-api/codex"}, Cred: core.Header{{Name: "Authorization", Value: off.Header.Get("authorization")}},
		Reply: []byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n" +
			`{"rate_limit":null,"credits":{"has_credits":true,"unlimited":false,"balance":"62500.0000000000"}}`)}
	_, res, err := r.Side(t, core.Side[ir.Request, ir.Event]{Mid: &ir.Request{}, Class: llm.ClassQuotaQuery})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range res.Meter {
		if strings.Contains(m.Name, "credit") || strings.Contains(m.Name, "balance") {
			t.Errorf("不该交点数的计量：%+v", m)
		}
	}
}
