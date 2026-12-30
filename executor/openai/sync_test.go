package openai

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"rosetta/conv/codex"
	"rosetta/executor/oauth"
	"rosetta/sdk/cred"

	"rosetta/testsupport/fakecodex"
)

// syncExec 建执行器：凭据里只有 cx01（freshCred）。
func syncExec(fc *fakecodex.Server, version func() string) *Executor {
	creds := newCreds()
	creds.put("cx01", freshCred())
	return New(Options{
		NewTokens: oauth.Maker(creds, fixedNow),
		BaseURL:   fc.URL + "/backend-api/codex",
		Settings:  tokenAt(fc.URL+"/oauth/token", version),
		Now:       fixedNow,
	})
}

// 刷新请求的 User-Agent 用平台选项 client_version 填 {version}。
func TestRefreshUserAgentVersion(t *testing.T) {
	for _, c := range []struct{ version, want string }{{"0.180.0", "0.180.0"}, {"", codex.Defaults().ClientVersion}} {
		f := newFake(t)
		e := f.exec(fixedNow)
		e.opt.Settings = tokenAt(f.srv.URL+"/oauth/token", func() string { return c.version })
		a := f.writeCred(freshCred())
		if err := e.RefreshVersion(context.Background(), a, v1, f.srv.Client()); err != nil {
			t.Fatal(err)
		}
		if ua := f.tokHdrs[0].Get("User-Agent"); ua != "codex_cli_rs/"+c.want+" (Ubuntu 22.4.0; x86_64) xterm-256color" {
			t.Errorf("版本号 %q：刷新请求的 User-Agent %q", c.version, ua)
		}
	}
}

// Models：GET {BaseURL}/models?client_version=<当前生效的版本号>，头和发对话一样；清单按版本号过滤（假服务照真上游）。
func TestModels(t *testing.T) {
	fc := fakecodex.New(t)
	version := "0.146.0"
	e := syncExec(fc, func() string { return version })
	a := cred.Account{ID: "cx01", Slot: "oauth", Headers: map[string]string{"X-Up": "u"}}
	ms, err := e.Models(context.Background(), a, http.DefaultClient)
	if err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, m := range ms {
		slugs = append(slugs, m.Slug)
	}
	if strings.Join(slugs, ",") != "gpt-5.6-sol,gpt-5.6-terra,gpt-5.6-luna,codex-auto-review" {
		t.Fatalf("0.146.0 的清单：%v", slugs)
	}
	if ms[3] != (cred.ModelEntry{Slug: "codex-auto-review", Visibility: "hide", Priority: 12, MinVersion: "0.98.0"}) {
		t.Fatalf("清单项：%+v", ms[3])
	}
	reqs := fc.Requests()
	r := reqs[len(reqs)-1]
	if r.Path != "/backend-api/codex/models" || r.Header.Get("Version") != "0.146.0" || r.Header.Get("X-Up") != "u" ||
		r.Header.Get("Chatgpt-Account-Id") != "acct-1" || r.Header.Get("Accept") != "application/json" {
		t.Fatalf("请求不对：%s %v", r.Path, r.Header)
	}
	eqSecret(t, "Authorization", r.Header.Get("Authorization"), "Bearer test-access-1")

	version = ""
	ms, err = e.Models(context.Background(), a, http.DefaultClient)
	if err != nil || len(ms) != len(fakecodex.DefaultModels) {
		t.Fatalf("%s 的清单应该是全部 %d 个：%d 个，err %v", codex.Defaults().ClientVersion, len(fakecodex.DefaultModels), len(ms), err)
	}

	if _, err := e.Models(context.Background(), cred.Account{ID: "cx09", Slot: "oauth"}, http.DefaultClient); err == nil {
		t.Fatal("凭据读不了时应该报错")
	}
}
