package google

import (
	"strings"
	"testing"
	"time"

	"rosetta/conv/antigravity"
	"rosetta/sdk/opt"
)

// 插件选项（11-27）：改了 client_secret、刷新请求头、开通的路径和客户端头、接口请求头，刷新、开通的请求跟着变。
func TestOptionsChangeRequests(t *testing.T) {
	e := newEnv(t)
	e.ex.opt.Settings = withSettings(func(o *antigravity.Options) {
		o.TokenURL = e.fa.URL + "/token"
		o.ClientSecret = "custom-secret-9z"
		o.RefreshHeaders = []opt.Header{{Name: "Host"}, {Name: "User-Agent", Value: "my-agent/{version}"}, {Name: "Content-Length"},
			{Name: "Content-Type", Value: "application/x-www-form-urlencoded"}}
		o.APIHeaders = map[string]string{"User-Agent": "hub-x/{version}"}
		o.OnboardAPIClient = "gl-node/99"
	})
	e.fa.SetOnboard(0, "proj-new")
	a := e.add(t, "ag01", time.Time{}, "") // 没有过期时刻：先刷新；没有项目：开通
	if _, err := e.build(t, a); err != nil {
		t.Fatal(err)
	}
	tok := e.fa.Requests()[0]
	ver := antigravity.Defaults().ClientVersion
	if tok.Header.Get("User-Agent") != "my-agent/"+ver || !strings.Contains(string(tok.Body), "client_secret=custom-secret-9z") ||
		tok.Header.Get("Accept-Encoding") == "gzip" {
		t.Errorf("刷新请求：%v %s", tok.Header, tok.Body)
	}
	load := e.fa.Calls("loadCodeAssist")
	onb := e.fa.Calls("onboardUser")
	if len(load) == 0 || load[0].Header.Get("User-Agent") != "hub-x/"+ver {
		t.Errorf("loadCodeAssist 的头：%v", load)
	}
	if len(onb) == 0 || onb[0].Header.Get("X-Goog-Api-Client") != "gl-node/99" {
		t.Errorf("onboardUser 的头：%v", onb)
	}
}
