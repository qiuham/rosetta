package app_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/app"
	"rosetta/store"
	"rosetta/testsupport/fakeapi"
)

// 订阅套餐（v4-plans）：查额度时插件从回复里认出套餐，记进数据库。全用假上游。

// waitPlan 等号 id 的套餐记进数据库（reporter 经 Recorder 异步写），直到是 want。
func waitPlan(t *testing.T, gw *app.Gateway, id, want string) {
	t.Helper()
	last := ""
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		ps, err := gw.Store.Plans(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			if p.Account == id {
				if last = p.Name; last == want {
					return
				}
			}
		}
	}
	t.Fatalf("数据库里 %s 的套餐：%q，要 %q", id, last, want)
}

// Codex：wham/usage 的 plan_type plus（假上游）认成 Plus。不多发请求。
func TestPlanCodexProbe(t *testing.T) {
	e := newEnv(t, []string{"cx01"}, conf{})
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.gw.Probe(context.Background(), "cx01"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(codexPaths(e, "/wham/"), ","); got != "/backend-api/wham/rate-limit-reset-credits,/backend-api/wham/usage" {
		t.Fatalf("请求的先后（没有多发）：%v", got)
	}
	waitPlan(t, e.gw, "cx01", "Plus")
}

// Antigravity：loadCodeAssist 的 paidTier g1-ultra-tier（假上游）认成 Ultra。loadCodeAssist 只发一次。
func TestPlanAntigravityProbe(t *testing.T) {
	e := newAGEnv(t, "proj-1")
	e.fa.SetProject("proj-1")
	if err := e.gw.Refresh(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.gw.Probe(context.Background(), "ag01"); err != nil {
		t.Fatal(err)
	}
	if n := len(e.fa.Calls("loadCodeAssist")); n != 1 {
		t.Fatalf("loadCodeAssist 发了 %d 个", n)
	}
	waitPlan(t, e.gw, "ag01", "Ultra")
}

// Claude：查额度先发 GET /api/oauth/profile（头照官方），再发 /api/oauth/usage；profile 的 rate_limit_tier 认成 Max 20x。
// profile 失败不算查额度失败。
func TestPlanClaudeProbe(t *testing.T) {
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`,
		errOpts, apiAccount{id: "cc01", auth: account.AuthOAuth})
	e.fa.SetProfile(fakeapi.Reply{Status: 200, Body: `{"account":{"uuid":"` + fakeapi.AccountUUID + `","has_claude_max":true,"has_claude_pro":false},` +
		`"organization":{"uuid":"00000000-0000-4000-8000-0000000000b2","organization_type":"claude_max","rate_limit_tier":"default_claude_max_20x"}}`})
	res, err := e.gw.Probe(context.Background(), "cc01")
	if err != nil || res.Status != 200 || res.Error != "" {
		t.Fatalf("查额度：%+v %v", res, err)
	}
	paths, prof := oauthCalls(e)
	if got := strings.Join(paths, ","); !strings.HasSuffix(got, "/api/oauth/profile,/api/oauth/usage?cedar_ember=1&skip_spend=1") {
		t.Fatalf("先后：%s", got)
	}
	h := prof[len(prof)-1].Header
	if h.Get("User-Agent") != "claude-code/2.1.331" || h.Get("Cache-Control") != "no-cache" || h.Get("Anthropic-Beta") != "" {
		t.Fatalf("profile 的头：%v", h)
	}
	waitPlan(t, e.gw, "cc01", "Max 20x")
	st, err := store.AccountStatuses(context.Background(), e.gw.Store, time.Now())
	if err != nil || len(st) != 1 || st[0].Plan.Name != "Max 20x" {
		t.Fatalf("账号状态：%+v %v", st, err)
	}
	e.fa.SetProfile(fakeapi.Reply{Status: 500, Body: `{}`})
	if res, err := e.gw.Probe(context.Background(), "cc01"); err != nil || res.Status != 200 || res.Error != "" {
		t.Fatalf("profile 失败不算查额度失败：%+v %v", res, err)
	}
}

// oauthCalls 是假上游收到的 /api/oauth/ 请求的路径（按先后），和其中的 profile 请求。
func oauthCalls(e *apiEnv) ([]string, []fakeapi.Recorded) {
	var paths []string
	var prof []fakeapi.Recorded
	for _, r := range e.fa.Requests() {
		if strings.HasPrefix(r.Path, "/api/oauth/") {
			paths = append(paths, r.Path)
		}
		if r.Path == "/api/oauth/profile" {
			prof = append(prof, r)
		}
	}
	return paths, prof
}
