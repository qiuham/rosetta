package admin

import (
	"strings"
	"testing"
	"time"

	"rosetta/store"
)

func TestParseCallback(t *testing.T) {
	for _, c := range []struct {
		in     string
		code   string
		state  string
		errsub string
	}{
		{"http://localhost:1455/auth/callback?code=a&state=b", "a", "b", ""},
		{"http://localhost:1455/auth/callback?code=a&state=b#frag", "a", "b", ""},
		{"http://localhost:1455/auth/callback?code=a&state=b&scope=x+profile&iss=https%3A%2F%2Fauth.openai.com", "a", "b", ""},
		{"code=a&state=b#frag", "a", "b", ""},
		{"http://localhost:54545/callback?code=a#STATE", "a", "STATE", ""},
		{"code=a#STATE", "a", "STATE", ""},
		{"?error=access_denied&error_description=User+denied", "", "", ""},
		{"c#STATE", "c#STATE", "", ""},
		{"http://localhost:1455/auth/callback?code=a&code=b&state=c", "", "", "出现了两次"},
		{"code=a&state=b&state=c", "", "", "出现了两次"},
		{"?code=" + strings.Repeat("a", 4096), "", "", "太长"},
	} {
		q, err := parseCallback(c.in)
		if c.errsub != "" {
			if err == nil || !strings.Contains(err.Error(), c.errsub) {
				t.Errorf("%.60s：要错（含 %q），得 %v %v", c.in, c.errsub, q, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%.60s：%v", c.in, err)
			continue
		}
		if q.Get("code") != c.code || q.Get("state") != c.state {
			t.Errorf("%.60s：code=%q state=%q，要 %q %q", c.in, q.Get("code"), q.Get("state"), c.code, c.state)
		}
	}
}

func TestIdentityConflict(t *testing.T) {
	cur := store.Credential{Email: "A@Example.com", AccountID: "acct-1", OrganizationUUID: "org-1"}
	if conflict(cur, store.Credential{Email: "a@example.com", AccountID: "acct-1", OrganizationUUID: "org-1"}) {
		t.Fatal("同一身份不该冲突")
	}
	for _, next := range []store.Credential{
		{Email: "b@example.com", AccountID: "acct-1", OrganizationUUID: "org-1"},
		{AccountID: "acct-1", OrganizationUUID: "org-1"}, // 新凭据没拿到邮箱：不许静默覆盖
		{Email: "a@example.com", OrganizationUUID: "org-1"},
		{Email: "a@example.com", AccountID: "acct-1"},
	} {
		if !conflict(cur, next) {
			t.Errorf("原号知道、新凭据缺了或不一样，应该算别的号：%+v", next)
		}
	}
	if conflict(store.Credential{}, store.Credential{Email: "b@example.com"}) {
		t.Fatal("原号什么都不知道时不算冲突")
	}
	if !sameAccount(cur, store.Credential{Email: "a@example.com"}) {
		t.Fatal("同一个邮箱、别的项新凭据不知道：算同一个号")
	}
	if sameAccount(cur, store.Credential{Email: "a@example.com", AccountID: "acct-2"}) {
		t.Fatal("账号编号不一样：不算同一个号")
	}
	_ = time.Time{}
}
