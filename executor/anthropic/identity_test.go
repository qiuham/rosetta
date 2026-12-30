package anthropic_test

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	conv "rosetta/conv/anthropic"
	"rosetta/sdk/cred"
	"rosetta/testsupport/fakeapi"
)

// 订阅号自己的身份（identity.go）：第一次用时生成 device_id（64 位十六进制）存下，之后固定；账号编号没有时取一次 profile 存下；
// 刷新令牌的回复带 account.uuid 时记下（TestIdentityFromRefresh）；api key 号不带。
func TestIdentity(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Hour))
	c1 := e.cred(t, a)
	dev := c1.Attrs[conv.AttrDeviceID]
	if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(dev) || c1.Attrs[conv.AttrAccountUUID] != fakeapi.AccountUUID {
		t.Fatalf("第一次用：device_id 要是 64 位十六进制、账号编号要从 profile 取：%v", c1.Attrs)
	}
	stored, err := e.st.Credential(context.Background(), "cc01", "oauth")
	if err != nil || stored.DeviceID != dev || stored.AccountID != fakeapi.AccountUUID || stored.Email != "test@example.com" ||
		stored.OrganizationName != "test-org" || stored.OrganizationUUID == "" {
		t.Fatalf("要存进凭据（账号编号、邮箱、组织，照 CPA）：%v", err)
	}
	profiles := func() int { return profileCount(t, e) }
	if c1.Attrs[conv.AttrEmail] != "test@example.com" {
		t.Fatalf("邮箱要交给转换器（补 userEmail 块）：%v", c1.Attrs)
	}
	if c2 := e.cred(t, a); c2.Attrs[conv.AttrDeviceID] != dev || c2.Attrs[conv.AttrEmail] != "test@example.com" || profiles() != 1 {
		t.Fatalf("第二次用：device_id 要固定、不再取 profile（取了 %d 次）", profiles())
	}
	k := e.add(t, "ak01", cred.AuthAPIKey, time.Time{})
	if ck := e.cred(t, k); len(ck.Attrs) != 0 {
		t.Fatalf("api key 号不带身份：%v", ck.Attrs)
	}
}

// profileCount 是假上游收到几次 profile 请求；查头照官方。
func profileCount(t *testing.T, e *env) int {
	t.Helper()
	n := 0
	for _, q := range e.fa.Requests() {
		if strings.HasSuffix(q.Path, "/api/oauth/profile") {
			n++
			if q.Header.Get("User-Agent") == "" || q.Header.Get("Cache-Control") != "no-cache" {
				t.Error("profile 请求的头不照官方")
			}
		}
	}
	return n
}

// 账号层的覆盖优先（不取 profile）。
func TestIdentityOverride(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Hour))
	a.Identity = map[string]string{"device_id": strings.Repeat("ab", 32), "account_uuid": "11111111-2222-4333-8444-555555555555"}
	if c3 := e.cred(t, a); c3.Attrs[conv.AttrDeviceID] != strings.Repeat("ab", 32) || c3.Attrs[conv.AttrAccountUUID] != "11111111-2222-4333-8444-555555555555" {
		t.Fatalf("账号层覆盖要优先：%v", c3.Attrs)
	}
	if profileCount(t, e) != 0 {
		t.Fatal("有覆盖时不取 profile")
	}
}

// 刷新令牌的回复带 account.uuid：记进凭据（没取过 profile 也有）。
func TestIdentityFromRefresh(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Minute)) // 快过期：取凭据时先刷新
	c := e.cred(t, a)
	stored, err := e.st.Credential(context.Background(), "cc01", "oauth")
	if err != nil || stored.AccountID != fakeapi.AccountUUID || c.Attrs[conv.AttrAccountUUID] != fakeapi.AccountUUID {
		t.Fatalf("刷新回复里的 account.uuid 要记下：%v", err)
	}
}

// profile 回 403 或 uuid 为空：照 CPA 用号的稳定种子派生固定的 UUID（UUIDv5）存下；别的失败（500）：这次取凭据失败，不用客户端的。
func TestIdentityProfileFallback(t *testing.T) {
	// 期望值用 Python uuid.uuid5(UUID("6ba7b812-9dad-11d1-80b4-00c04fd430c8"), "cpa-claude-code-cli-account|auth-id|cc01") 算的
	const stable = "3ebc2746-f26e-5cbe-adb0-dff16f2d8476"
	for name, rp := range map[string]fakeapi.Reply{
		"403":     {Status: 403, Body: `{"type":"error","error":{"type":"permission_error"}}`},
		"uuid 为空": {Status: 200, Body: `{"account":{"uuid":""}}`},
	} {
		e := newEnv(t, nil)
		e.fa.SetProfile(rp)
		a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Hour))
		if c := e.cred(t, a); c.Attrs[conv.AttrAccountUUID] != stable {
			t.Errorf("%s：要用派生的 UUID，得到 %q", name, c.Attrs[conv.AttrAccountUUID])
		}
		if st, _ := e.st.Credential(context.Background(), "cc01", "oauth"); st.AccountID != stable {
			t.Errorf("%s：派生的 UUID 要存下", name)
		}
	}
	// 令牌失效（profile 回 401）：先刷新一次再取，取到了
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, time.Time{})
	e.fa.Expire("test-oauth-access-0")
	if c := e.cred(t, a); c.Attrs[conv.AttrAccountUUID] != fakeapi.AccountUUID || c.Header.Get("Authorization") != "Bearer test-oauth-access-1" {
		t.Fatalf("profile 回 401 要先刷新再取：%v", c.Attrs)
	}
	e = newEnv(t, nil)
	e.fa.SetProfile(fakeapi.Reply{Status: 500, Body: `oops`})
	a = e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Hour))
	if _, err := e.ex.Credential(context.Background(), a, http.DefaultClient); err == nil {
		t.Fatal("profile 回 500：这次取凭据要失败")
	}
	if st, _ := e.st.Credential(context.Background(), "cc01", "oauth"); st.AccountID != "" {
		t.Fatal("失败时不存账号编号")
	}
}

// TestRefreshNotesPlan：刷新令牌以后照官方 Claude Code 取一次 profile，按号合并后的选项 plans 认订阅套餐，记进库
// （v4-plans 当时说登录、刷新不认，等 v4-options；v4-integ 补上）。取不到 profile 时不记，刷新照样成功。
func TestRefreshNotesPlan(t *testing.T) {
	e := newEnv(t, nil)
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Minute)) // 快过期：取凭据时先刷新
	e.fa.SetProfile(fakeapi.Reply{Status: 200, Body: `{"account":{"uuid":"u-1","has_claude_max":true},` +
		`"organization":{"uuid":"o-1","organization_type":"claude_max","rate_limit_tier":"default_claude_max_20x"}}`})
	e.cred(t, a)
	ps, err := e.st.Plans(context.Background())
	if err != nil || len(ps) != 1 || ps[0].Account != "cc01" || ps[0].Name != "Max 20x" {
		t.Fatalf("刷新后记的套餐：%+v %v", ps, err)
	}
	b := e.add(t, "cc02", cred.AuthOAuth, t0.Add(time.Minute))
	e.fa.SetProfile(fakeapi.Reply{Status: 500, Body: `oops`})
	if c := e.cred(t, b); c.Header.Get("Authorization") == "" {
		t.Fatal("profile 取不到时刷新也要成功")
	}
	if ps, _ := e.st.Plans(context.Background()); len(ps) != 1 {
		t.Fatalf("profile 取不到时不该记套餐：%+v", ps)
	}
}
