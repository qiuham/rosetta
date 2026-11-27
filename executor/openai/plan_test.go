package openai

import (
	"context"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/executor/oauth"
	"rosetta/sdk/cred"
)

// TestCredentialPlanAttrs：凭据属性带上令牌里的套餐编号（v4-plans）：先看 id_token，没有再看 access_token；都没有时不带。
func TestCredentialPlanAttrs(t *testing.T) {
	f := newFake(t)
	e := f.exec(fixedNow)
	plan := func(p string) string {
		return jwt(map[string]any{"exp": fixedNow().Add(time.Hour).Unix(), "https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": p}})
	}
	for _, c := range []struct {
		name, id, access, want string
	}{
		{"id_token 的", plan("prolite"), plan("plus"), "prolite"},
		{"id_token 没有时看 access_token", "", plan("team"), "team"},
		{"都没有", "", "", ""},
	} {
		cr := freshCred()
		cr.IDToken = c.id
		if c.access != "" {
			cr.AccessToken = c.access
		}
		r, err := e.Credential(context.Background(), f.writeCred(cr), f.srv.Client())
		if err != nil || r.Attrs[codex.AttrPlanType] != c.want {
			t.Errorf("%s：%q %v", c.name, r.Attrs[codex.AttrPlanType], err)
		}
	}
}

// TestRefreshNotesPlan：刷新令牌以后按新 id_token 的 chatgpt_plan_type 认套餐，用号合并后的选项 plans 换成显示名，记进库；
// 登录（Redeem）同样认（v4-plans 当时说登录、刷新不认，等 v4-options；v4-integ 补上）。
func TestRefreshNotesPlan(t *testing.T) {
	f := newFake(t)
	f.tokenBody = `{"access_token":"test-access-new","refresh_token":"test-refresh-new","expires_in":3600,"id_token":"` +
		jwt(map[string]any{"https://api.openai.com/auth": map[string]any{"chatgpt_plan_type": "pro"}}) + `"}`
	o := codex.Defaults()
	o.TokenURL = f.srv.URL + "/oauth/token"
	o.Plans["pro"] = "专业 20 倍"
	e := New(Options{BaseURL: f.srv.URL, NewTokens: oauth.Maker(f.creds, fixedNow), Now: fixedNow,
		Settings: func(cred.Account) *codex.Options { return &o }})
	c := freshCred()
	c.ExpiresAt = t0.Add(time.Minute)
	if _, err := e.Credential(context.Background(), f.writeCred(c), f.srv.Client()); err != nil {
		t.Fatal(err)
	}
	if len(f.creds.plans) != 1 || f.creds.plans[0].Name != "专业 20 倍" || !f.creds.plans[0].SeenAt.Equal(t0) {
		t.Fatalf("刷新后记的套餐：%+v", f.creds.plans)
	}
	got, err := e.Redeem(context.Background(), f.srv.Client(), "code", "verifier", "")
	if err != nil || got.Plan != "专业 20 倍" {
		t.Fatalf("登录认出的套餐：%q %v", got.Plan, err)
	}
}
