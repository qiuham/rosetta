package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/app"
	"rosetta/store"
	"rosetta/testsupport/fakeapi"
	"rosetta/testsupport/fakecodex"
)

// 重置卡和点数（v3-credits）：查额度时一起查、记进数据库；用卡只发一次、不重试，6 种结果各回给管理员；结果不明时同一张卡
// 10 分钟内再用沿用同一个编号。全用假上游。

// waitCredits 等号 id 的卡、点数记进数据库（reporter 经 Recorder 异步写），直到 ok。
func waitCredits(t *testing.T, gw *app.Gateway, id string, ok func(store.Credits) bool) store.Credits {
	t.Helper()
	var last store.Credits
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		cs, err := gw.Store.Credits(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cs {
			if c.Account == id {
				last = c
				if ok(c) {
					return c
				}
			}
		}
	}
	t.Fatalf("数据库里 %s 的卡、点数：%+v", id, last)
	return last
}

var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Codex：查额度先发 GET wham/rate-limit-reset-credits，再发 GET wham/usage；能用的两张卡按到期早晚记下（来源 openai），
// 用过的那张不记；wham/usage 回复里的点数余额不记（点数 11-27 去掉了）。
func TestCreditsCodex(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	res, err := e.gw.Probe(context.Background(), "cx01")
	if err != nil || res.Error != "" || res.CardsError != "" {
		t.Fatalf("查额度：%+v %v", res, err)
	}
	if got := strings.Join(codexPaths(e, "/wham/"), ","); got != "/backend-api/wham/rate-limit-reset-credits,/backend-api/wham/usage" {
		t.Fatalf("请求的先后：%v", got)
	}
	c := waitCredits(t, e.gw, "cx01", func(c store.Credits) bool { return !c.CardsAt.IsZero() })
	if got := cardsText(c); got != "cr_soon/1/openai,cr_late/1/openai 0" || c.HasBalance {
		t.Fatalf("存下的：%s", got)
	}
}

// Codex 用卡：用第一张（最早到期的），体是 credit_id、redeem_request_id；结果 already_redeemed 对成 already_used；只发一次。
func TestUseCardCodex(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.gw.Probe(context.Background(), "cx01"); err != nil {
		t.Fatal(err)
	}
	waitCredits(t, e.gw, "cx01", func(c store.Credits) bool { return len(c.Cards) == 2 })
	e.fc.PushConsume(fakecodex.Reply{Status: 200, Body: `{"code":"already_redeemed"}`})
	out, err := e.gw.UseCard(context.Background(), "cx01")
	if err != nil || out.Result != "already_used" || out.Unknown {
		t.Fatalf("用卡：%+v %v", out, err)
	}
	var uses []fakecodex.Recorded
	for _, r := range e.fc.Requests() {
		if strings.HasSuffix(r.Path, "/consume") {
			uses = append(uses, r)
		}
	}
	if len(uses) != 1 {
		t.Fatalf("用一次卡发了 %d 个", len(uses))
	}
	var body struct {
		CreditID string `json:"credit_id"`
		RedeemID string `json:"redeem_request_id"`
	}
	ok := json.Unmarshal(uses[0].Body, &body) == nil && body.CreditID == "cr_soon" && uuidV4.MatchString(body.RedeemID)
	if !ok || uses[0].Header.Get("Content-Type") != "application/json" || !strings.HasPrefix(uses[0].Header.Get("User-Agent"), "codex-tui/") {
		t.Fatalf("用卡的请求：%s %v", uses[0].Body, uses[0].Header)
	}
}

// codexPaths 是假 Codex 服务收到的、路径里有 part 的请求路径，按先后。
func codexPaths(e *env, part string) []string {
	var out []string
	for _, r := range e.fc.Requests() {
		if strings.Contains(r.Path, part) {
			out = append(out, r.Path)
		}
	}
	return out
}

// cardsText 把存下的卡、余额写成一行：编号/次数/来源,… 余额。
func cardsText(c store.Credits) string {
	var cs []string
	for _, k := range c.Cards {
		cs = append(cs, k.ID+"/"+strconv.Itoa(k.Left)+"/"+k.Source)
	}
	return strings.Join(cs, ",") + " " + strconv.FormatFloat(c.Balance, 'f', -1, 64)
}

// Antigravity：查额度先发 loadCodeAssist（请求体照 agy 样本，认套餐），再发 retrieveUserQuotaSummary；AI 点数不记（11-27 去掉了），
// 没有卡；不能用卡。
func TestCreditsAntigravity(t *testing.T) {
	e := newAGEnv(t, "proj-1")
	e.fa.SetProject("proj-1")
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	res, err := e.gw.Probe(context.Background(), "ag01")
	if err != nil || res.Error != "" || res.CardsError != "" {
		t.Fatalf("查额度：%+v %v", res, err)
	}
	load := e.fa.Calls("loadCodeAssist")
	if len(load) != 1 || string(load[0].Body) != `{"metadata":{"ideType":"ANTIGRAVITY"}}` || load[0].Proto != "HTTP/1.1" {
		t.Fatalf("loadCodeAssist %d 个：%+v", len(load), load)
	}
	waitPlan(t, e.gw, "ag01", "Ultra")
	if cs, err := e.gw.Store.Credits(context.Background()); err != nil || len(cs) != 0 {
		t.Fatalf("点数不该记：%+v %v", cs, err)
	}
	if _, err := e.gw.UseCard(context.Background(), "ag01"); !errors.Is(err, admin.ErrCardUnsupported) {
		t.Fatalf("Antigravity 不能用卡：%v", err)
	}
}

// usageWithCard 是 /api/oauth/usage 的回复：一张卡 g1（还能用 n 次）。
func usageWithCard(n int) fakeapi.Reply {
	return fakeapi.Reply{Status: 200, Body: `{"five_hour":{"utilization":100,"resets_at":"2026-11-24T14:20:00Z"},"seven_day":null,` +
		`"cedar_ember":{"eligible":true,"grants":[{"id":"g1","resets_left":` + string(rune('0'+n)) + `,"ends_at":"2099-12-03T00:00:00Z","clears":["five_hour"]}],"next_grant_id":"g1"}}`}
}

// claims 是上游收到的用卡请求。
func claims(e *apiEnv) []fakeapi.Recorded {
	var out []fakeapi.Recorded
	for _, r := range e.fa.Requests() {
		if strings.HasSuffix(r.Path, "/reset_rate_limits") {
			out = append(out, r)
		}
	}
	return out
}

// claimOK 查一个用卡请求和 Claude Code 程序代码对得上：地址、体 {program, grant_id, request_id}（先后也对）、头；返回这次的编号。
func claimOK(r fakeapi.Recorded) (string, bool) {
	var body struct {
		Program string `json:"program"`
		Grant   string `json:"grant_id"`
		ReqID   string `json:"request_id"`
	}
	if r.Method != http.MethodPost || r.Path != "/api/organizations/00000000-0000-4000-8000-0000000000b2/reset_rate_limits" ||
		json.Unmarshal(r.Body, &body) != nil || body.Program != "cedar_ember" || body.Grant != "g1" || !uuidV4.MatchString(body.ReqID) {
		return "", false
	}
	h := r.Header
	return body.ReqID, strings.HasPrefix(string(r.Body), `{"program":"cedar_ember","grant_id":"g1","request_id":"`) &&
		h.Get("Anthropic-Beta") == "oauth-2025-04-20" && h.Get("Content-Type") == "application/json" &&
		h.Get("Accept") == "application/json, text/plain, */*" && h.Get("X-App") == ""
}

// cardEnv 建一个 Claude 订阅号 cc01，查过一次额度，存下一张卡 g1。
func cardEnv(t *testing.T) *apiEnv {
	t.Helper()
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`,
		errOpts, apiAccount{id: "cc01", auth: account.AuthOAuth})
	if _, err := e.gw.UseCard(context.Background(), "cc01"); !errors.Is(err, admin.ErrCardUnsupported) || len(claims(e)) != 0 {
		t.Fatalf("没查过卡时不发：%v，发了 %d 个", err, len(claims(e)))
	}
	e.fa.Push(usageWithCard(9))
	if _, err := e.gw.Probe(context.Background(), "cc01"); err != nil {
		t.Fatal(err)
	}
	waitCredits(t, e.gw, "cc01", func(c store.Credits) bool { return len(c.Cards) == 1 })
	return e
}

// Claude：用卡发 POST /api/organizations/{组织}/reset_rate_limits（照 Claude Code 2.1.332 程序）；6 种结果原样回，认不出的算
// 暂不可用；每次只发一次；结果明确后换新编号，再查一次额度。
func TestUseCardClaude(t *testing.T) {
	e := cardEnv(t)
	var ids []string
	for i, result := range []string{"reset", "already_used", "not_limited", "cooldown", "ineligible", "unavailable", "something_new"} {
		e.fa.Push(fakeapi.Reply{Status: 200, Body: `{"result":"` + result + `","reason":null,"resets_left":3,"cleared":[]}`}, usageWithCard(9))
		out, err := e.gw.UseCard(context.Background(), "cc01")
		want := result
		if result == "something_new" {
			want = "unavailable" // 同程序的 .catch("unavailable")
		}
		if err != nil || out.Result != want || out.Unknown || out.Error != "" {
			t.Fatalf("%s：%+v %v", result, out, err)
		}
		cs := claims(e)
		id, ok := claimOK(cs[len(cs)-1])
		if len(cs) != i+1 || !ok {
			t.Fatalf("%s：发了 %d 个，最后一个 %s %s %v", result, len(cs)-i, cs[len(cs)-1].Path, cs[len(cs)-1].Body, cs[len(cs)-1].Header)
		}
		ids = append(ids, id)
		waitCredits(t, e.gw, "cc01", func(c store.Credits) bool { return len(c.Cards) == 1 }) // 用完再查一次额度
	}
	if ids[0] == ids[1] {
		t.Fatal("结果明确以后要换新编号")
	}
}

// Claude 用卡：上游 503 时结果不明、不重试，下次用同一张卡沿用同一个编号。
func TestUseCardClaudeFails(t *testing.T) {
	e := cardEnv(t)
	e.fa.Push(fakeapi.Reply{Status: 503, Body: `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`})
	out, err := e.gw.UseCard(context.Background(), "cc01")
	if err != nil || !out.Unknown || out.Result != "" || out.Error == "" || len(claims(e)) != 1 {
		t.Fatalf("503：%+v %v，发了 %d 个", out, err, len(claims(e)))
	}
	e.fa.Push(fakeapi.Reply{Status: 200, Body: `{"result":"reset"}`}, usageWithCard(1))
	if out, err := e.gw.UseCard(context.Background(), "cc01"); err != nil || out.Result != "reset" {
		t.Fatalf("再用：%+v %v", out, err)
	}
	cs := claims(e)
	a, _ := claimOK(cs[0])
	b, _ := claimOK(cs[1])
	if a != b || a == "" {
		t.Fatalf("结果不明后再用要沿用编号：%s %s", a, b)
	}
}

// Claude 用卡：上游 403（明说拒了）时结果明确、不重试，不摘除这个号。
func TestUseCardClaudeRefused(t *testing.T) {
	e := cardEnv(t)
	e.fa.Push(fakeapi.Reply{Status: 403, Body: `{"type":"error","error":{"type":"permission_error","message":"nope"}}`})
	out, err := e.gw.UseCard(context.Background(), "cc01")
	if err != nil || out.Unknown || out.Error != "nope" || len(claims(e)) != 1 {
		t.Fatalf("403：%+v %v，发了 %d 个", out, err, len(claims(e)))
	}
	if res, err := e.gw.Probe(context.Background(), "cc01"); err != nil || res.Error != "" {
		t.Fatalf("403 以后号还要能用：%+v %v", res, err)
	}
}
