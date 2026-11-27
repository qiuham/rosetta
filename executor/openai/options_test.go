package openai

import (
	"context"
	"net/url"
	"testing"
	"time"

	"rosetta/conv/codex"
	"rosetta/executor/oauth"
	"rosetta/sdk/cred"
	"rosetta/sdk/opt"
)

// 插件选项（11-27）：改了 client_id、刷新的 scope 和头、提前刷新、授权地址，刷新请求、登录地址跟着变。
func TestOptionsChangeRequests(t *testing.T) {
	f := newFake(t)
	o := codex.Defaults()
	o.TokenURL = f.srv.URL + "/oauth/token"
	o.ClientID = "app_custom"
	o.RefreshScope = "openid"
	o.RefreshHeaders = []opt.Header{{Name: "Content-Type", Value: "application/x-www-form-urlencoded"}, {Name: "User-Agent", Value: "my-agent/{version}"}, {Name: "X-Extra", Value: "1"}}
	o.RefreshSkew = 3600 // 1 小时：还有 30 分钟过期的令牌也要刷
	o.AuthURL, o.RedirectURI, o.AuthScope = "https://auth.example/authorize", "http://localhost:9999/cb", "openid email"
	e := New(Options{BaseURL: f.srv.URL, NewTokens: oauth.Maker(f.creds, fixedNow), Now: fixedNow, Settings: func(cred.Account) *codex.Options { return &o }})
	c := freshCred()
	c.ExpiresAt = t0.Add(30 * time.Minute)
	if _, err := e.Credential(context.Background(), f.writeCred(c), f.srv.Client()); err != nil {
		t.Fatal(err)
	}
	if f.refreshN.Load() != 1 {
		t.Fatalf("提前刷新改成 1 小时，30 分钟后过期的令牌应刷新：刷了 %d 次", f.refreshN.Load())
	}
	form, h := f.forms[0], f.tokHdrs[0]
	if form["client_id"][0] != "app_custom" || form["scope"][0] != "openid" {
		t.Errorf("刷新表单：client_id=%v scope=%v", form["client_id"], form["scope"])
	}
	if h.Get("User-Agent") != "my-agent/"+o.ClientVersion || h.Get("X-Extra") != "1" || h.Get("Originator") != "" {
		t.Errorf("刷新请求头：%v", h)
	}
	u, err := url.Parse(e.AuthURL("st", "ch"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if u.Host != "auth.example" || q.Get("client_id") != "app_custom" || q.Get("redirect_uri") != "http://localhost:9999/cb" || q.Get("scope") != "openid email" {
		t.Errorf("登录地址：%s", u)
	}
}
