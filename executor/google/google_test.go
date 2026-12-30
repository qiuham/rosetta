package google

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rosetta/executor/oauth"
	"rosetta/sdk/cred"

	"rosetta/conv/antigravity"
	"rosetta/core"
	"rosetta/store"
	"rosetta/store/sqlite"
	"rosetta/testsupport/fakeag"
)

// 测试里的令牌全是假值。

var t0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

type env struct {
	fa *fakeag.Server
	st store.Store
	ex *Executor
}

func newEnv(t *testing.T) *env {
	t.Helper()
	fa := fakeag.New(t)
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ex := New(Options{BaseURL: fa.URL, Settings: withSettings(func(o *antigravity.Options) { o.TokenURL = fa.URL + "/token" }),
		Creds: st, NewTokens: oauth.Maker(st, func() time.Time { return t0 }), Fetch: core.NewFetcher(), Now: func() time.Time { return t0 }})
	ex.pollWait = time.Millisecond
	return &env{fa: fa, st: st, ex: ex}
}

// withSettings 是执行器读的平台选项：默认值（official.yaml）改上 f。
func withSettings(f func(o *antigravity.Options)) func(cred.Account) *antigravity.Options {
	o := antigravity.Defaults()
	f(&o)
	return func(cred.Account) *antigravity.Options { return &o }
}

// add 加一个号：令牌 test-ag-access-0、test-ag-refresh-0，exp 时过期；project 为空表示要开通。
func (e *env) add(t *testing.T, id string, exp time.Time, project string) cred.Account {
	t.Helper()
	c := store.Credential{AccessToken: "test-ag-access-0", RefreshToken: "test-ag-refresh-0", ExpiresAt: exp, ProjectID: project, State: store.StateOK}
	e.fa.AddToken(c.AccessToken, c.RefreshToken)
	if err := e.st.AddAccount(context.Background(), store.Account{ID: id, Platform: "ag", Auth: cred.AuthOAuth, Enabled: true}, c); err != nil {
		t.Fatal(err)
	}
	return cred.Account{ID: id, Auth: cred.AuthOAuth, Slot: "oauth"}
}

// build 取凭据：凭据槽的 Authorization 和随凭据来的项目编号。
func (e *env) build(t *testing.T, a cred.Account) (core.Credential, error) {
	t.Helper()
	return e.ex.Credential(context.Background(), a, http.DefaultClient)
}

func (e *env) cred(t *testing.T, id string) store.Credential {
	t.Helper()
	c, err := e.st.Credential(context.Background(), id, "oauth")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestCredential：凭据槽是 Authorization: Bearer，项目编号放在 Attrs["project"]；有项目编号就不开通。
// 地址、补外层、请求头归 conv/antigravity，逐字节对照见 test/compare*。
func TestCredential(t *testing.T) {
	e := newEnv(t)
	a := e.add(t, "ag01", t0.Add(time.Hour), "proj-abc123")
	c, err := e.build(t, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Header) != 1 || c.Header.Get("Authorization") != "Bearer test-ag-access-0" || c.Version != cred.VersionOf("test-ag-access-0") {
		t.Fatal("凭据槽不对")
	}
	if c.Attrs["project"] != "proj-abc123" {
		t.Fatalf("项目编号：%q", c.Attrs["project"])
	}
	if n := len(e.fa.Calls("loadCodeAssist")); n != 0 {
		t.Fatalf("有项目编号还去开通：%d", n)
	}
}

// TestRefresh：没有过期时刻当作已过期，先刷新；Google 不回新的 refresh token，继续用旧的；不碰项目编号。
func TestRefresh(t *testing.T) {
	e := newEnv(t)
	a := e.add(t, "ag01", time.Time{}, "proj-abc123")
	r, err := e.build(t, a)
	if err != nil {
		t.Fatal(err)
	}
	c := e.cred(t, "ag01")
	if r.Header.Get("Authorization") != "Bearer test-ag-access-1" || c.AccessToken != "test-ag-access-1" ||
		c.RefreshToken != "test-ag-refresh-0" || c.ProjectID != "proj-abc123" || !c.ExpiresAt.Equal(t0.Add(3599*time.Second)) {
		t.Fatalf("刷新后：令牌换了 %v，refresh 留着 %v，项目 %q，过期 %v", c.AccessToken == "test-ag-access-1",
			c.RefreshToken == "test-ag-refresh-0", c.ProjectID, c.ExpiresAt)
	}
	tok := e.fa.Requests()[0]
	if tok.Header.Get("User-Agent") != "Go-http-client/1.1" || !strings.Contains(string(tok.Body), "client_secret=") {
		t.Fatalf("刷新请求：%v", tok.Header)
	}
	// 401 以后强制刷新；refresh token 作废时写 relogin。
	e.fa.PushToken(fakeag.Reply{Status: 400, Body: `{"error":"invalid_grant","error_description":"Token has been expired or revoked."}`})
	err = e.ex.RefreshVersion(context.Background(), a, r.Version, http.DefaultClient)
	if ae, ok := cred.IsAuth(err); !ok || ae.Reason != cred.AuthRelogin || e.cred(t, "ag01").State != store.StateRelogin {
		t.Fatalf("invalid_grant：%v", err)
	}
}

// TestProvisionLoad：没有项目编号时 loadCodeAssist 拿到，写回数据库；第二次不再开通；并发的请求只开通一次。
func TestProvisionLoad(t *testing.T) {
	e := newEnv(t)
	e.fa.SetProject("proj-from-load")
	a := e.add(t, "ag01", t0.Add(time.Hour), "")
	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.build(t, a); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if _, err := e.build(t, a); err != nil {
		t.Fatal(err)
	}
	if n := len(e.fa.Calls("loadCodeAssist")); n != 1 {
		t.Fatalf("开通了 %d 次", n)
	}
	load := e.fa.Calls("loadCodeAssist")[0]
	if string(load.Body) != `{"metadata":{"ideType":"ANTIGRAVITY"}}` || load.Header.Get("Authorization") != "Bearer test-ag-access-0" {
		t.Fatalf("loadCodeAssist：%s", load.Body)
	}
	if c := e.cred(t, "ag01"); c.ProjectID != "proj-from-load" {
		t.Fatalf("项目编号：%q", c.ProjectID)
	}
}

// TestProvisionOnboard：loadCodeAssist 没有项目编号时用默认等级 onboardUser，done=false 时再问，done=true 时取项目编号。
func TestProvisionOnboard(t *testing.T) {
	e := newEnv(t)
	e.fa.SetOnboard(2, "proj-new")
	a := e.add(t, "ag01", t0.Add(time.Hour), "")
	r, err := e.build(t, a)
	if err != nil {
		t.Fatal(err)
	}
	if r.Attrs["project"] != "proj-new" || e.cred(t, "ag01").ProjectID != "proj-new" {
		t.Fatalf("项目编号：%q", r.Attrs["project"])
	}
	ob := e.fa.Calls("onboardUser")
	if len(ob) != 3 || !strings.Contains(string(ob[0].Body), `"tierId":"free-tier"`) ||
		ob[0].Header.Get("X-Goog-Api-Client") != "gl-node/22.21.1" || !strings.HasSuffix(ob[0].Header.Get("User-Agent"), " google-api-nodejs-client/10.3.0") {
		t.Fatalf("onboardUser 问了 %d 次：%v", len(ob), ob[0].Header)
	}
}

// TestProvisionFailures：403 写 needs_human、回 *AuthError、Check 不过；503 只算这次失败，state 不变。
func TestProvisionFailures(t *testing.T) {
	e := newEnv(t)
	a := e.add(t, "ag01", t0.Add(time.Hour), "")
	e.fa.FailLoad(fakeag.GoogleError(503, "UNAVAILABLE", "backend unavailable", ""))
	_, err := e.build(t, a)
	if _, auth := cred.IsAuth(err); err == nil || auth || e.cred(t, "ag01").State != store.StateOK {
		t.Fatalf("503：%v", err)
	}
	e.fa.FailLoad(fakeag.GoogleError(403, "PERMISSION_DENIED", "The caller does not have permission", ""))
	_, err = e.build(t, a)
	if ae, ok := cred.IsAuth(err); !ok || ae.Reason != cred.AuthNeedsHuman || e.cred(t, "ag01").State != store.StateNeedsHuman {
		t.Fatalf("403：%v", err)
	}
	if err := e.ex.Check(a); err == nil {
		t.Fatal("Check 应该不过")
	}
}

// TestSync：模型清单按名字排序，请求体带项目编号；每个模型的 quotaInfo 顺路交给 Options.Usage（一个模型一行，
// 窗口长度 0，已用 = 1 − remainingFraction）。
func TestSync(t *testing.T) {
	e := newEnv(t)
	var got []store.Usage
	e.ex.opt.Usage = func(us []store.Usage) { got = append(got, us...) }
	a := e.add(t, "ag01", t0.Add(time.Hour), "proj-abc123")
	ms, err := e.ex.Models(context.Background(), a, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, m := range ms {
		names = append(names, m.Slug)
	}
	if strings.Join(names, ",") != "claude-opus-4-6-thinking,gemini-4-neon-high,gemini-4-neon-low" {
		t.Fatalf("清单：%v", names)
	}
	if b := string(e.fa.Calls("fetchAvailableModels")[0].Body); b != `{"project":"proj-abc123"}` {
		t.Fatalf("请求体：%s", b)
	}
	reset := time.Date(2026, 11, 20, 15, 0, 0, 0, time.UTC)
	if len(got) != 3 {
		t.Fatalf("顺路的额度 %d 行：%+v", len(got), got)
	}
	for i, u := range got {
		if u.Account != "ag01" || u.Scope != names[i] || u.Minutes != 0 || u.UsedPercent != 20 || !u.ResetAt.Equal(reset) || !u.SeenAt.Equal(t0) {
			t.Fatalf("第 %d 行：%+v", i, u)
		}
	}
}

// 没有 quotaInfo、或 quotaInfo 里没有 remainingFraction 的模型不记；没有 resetTime 的重置时刻是零值。
func TestModelUsage(t *testing.T) {
	one := 1.0
	var ms map[string]modelInfo
	if err := json.Unmarshal([]byte(`{"a":{},"b":{"quotaInfo":{"resetTime":"2026-11-20T15:00:00Z"}},"c":{"quotaInfo":{"remainingFraction":1}}}`), &ms); err != nil {
		t.Fatal(err)
	}
	us := modelUsage(cred.Account{ID: "ag01", Gen: 7}, t0, []string{"a", "b", "c"}, ms)
	if len(us) != 1 || us[0].Gen != 7 || us[0].Scope != "c" || us[0].UsedPercent != 0 || !us[0].ResetAt.IsZero() || *ms["c"].QuotaInfo.RemainingFraction != one {
		t.Fatalf("%+v", us)
	}
}

// TestProvision401：开通时令牌被作废（401），先强制刷新再开通，不写 needs_human。
func TestProvision401(t *testing.T) {
	e := newEnv(t)
	e.fa.SetProject("proj-x")
	a := e.add(t, "ag01", t0.Add(time.Hour), "")
	e.fa.Expire("test-ag-access-0")
	r, err := e.build(t, a)
	if err != nil {
		t.Fatal(err)
	}
	c := e.cred(t, "ag01")
	if c.ProjectID != "proj-x" || c.State != store.StateOK || r.Header.Get("Authorization") != "Bearer test-ag-access-1" {
		t.Fatalf("项目 %q state %q", c.ProjectID, c.State)
	}
}

// TestDiscoverNotesPlan：登录时开通项目发的 loadCodeAssist，顺路按号合并后的选项 plans 认订阅套餐（paidTier 优先）。
// 没有 paidTier 时用 currentTier（v4-plans 当时说登录不认，等 v4-options；v4-integ 补上）。
func TestDiscoverNotesPlan(t *testing.T) {
	e := newEnv(t)
	e.fa.AddToken("test-ag-access-9", "test-ag-refresh-9")
	c := store.Credential{AccessToken: "test-ag-access-9"}
	e.fa.SetProject("proj-1")
	plan := ""
	if p, err := e.ex.discover(context.Background(), http.DefaultClient, cred.Account{}, c, &plan); err != nil || p != "proj-1" || plan != "Ultra" {
		t.Fatalf("有项目：%q %q %v", p, plan, err)
	}
	e.fa.SetProject("")
	e.fa.SetOnboard(0, "proj-2")
	if _, err := e.ex.discover(context.Background(), http.DefaultClient, cred.Account{}, c, &plan); err != nil || plan != "Free" {
		t.Fatalf("没有 paidTier 时用 currentTier：%q %v", plan, err)
	}
}
