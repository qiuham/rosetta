package anthropic_test

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	conv "rosetta/conv/anthropic"
	"rosetta/executor/anthropic"
	"rosetta/executor/oauth"
	"rosetta/sdk/cred"
	"rosetta/sdk/opt"
)

// 插件选项（11-27）：改了刷新的 client_id、scope、头，登录的地址、回调、scope，刷新请求、登录地址跟着变。
func TestOptionsChangeRequests(t *testing.T) {
	e := newEnv(t, nil)
	o := conv.SubDefaults()
	o.TokenURL = e.fa.URL + "/v1/oauth/token"
	o.ClientID = "custom-client"
	o.RefreshScope = "user:inference"
	o.RefreshHeaders = []opt.Header{{Name: "Content-Type", Value: "application/json"}, {Name: "User-Agent", Value: "my-agent/{version}"}}
	o.AuthURL, o.RedirectURI, o.AuthScope = "https://login.example/oauth", "http://localhost:7777/cb", "user:inference"
	e.ex = anthropic.New(anthropic.Options{BaseURL: e.fa.URL, Creds: e.st, NewTokens: oauth.Maker(e.st, func() time.Time { return t0 }), Now: func() time.Time { return t0 },
		Settings: func(cred.Account) *conv.SubOptions { return &o }})
	a := e.add(t, "cc01", cred.AuthOAuth, t0.Add(time.Minute))
	e.cred(t, a)
	var tok bool
	for _, q := range e.fa.Requests() {
		if strings.HasSuffix(q.Path, "/v1/oauth/token") {
			tok = true
			var body map[string]string
			_ = json.Unmarshal(q.Body, &body)
			if body["client_id"] != "custom-client" || body["scope"] != "user:inference" || q.Header.Get("User-Agent") != "my-agent/"+o.ClientVersion ||
				q.Header.Get("Accept") != "" {
				t.Errorf("刷新请求：client_id=%s scope=%s 头 %v", body["client_id"], body["scope"], q.Header)
			}
		}
	}
	if !tok {
		t.Fatal("应有刷新请求")
	}
	u, err := url.Parse(e.ex.AuthURL("st", "ch"))
	if err != nil {
		t.Fatal(err)
	}
	if q := u.Query(); u.Host != "login.example" || q.Get("client_id") != "custom-client" || q.Get("redirect_uri") != "http://localhost:7777/cb" ||
		q.Get("scope") != "user:inference" {
		t.Errorf("登录地址：%s", u)
	}
}
