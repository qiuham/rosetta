package admin_test

import (
	"net/http"
	"strings"
	"testing"
)

// 客户端的入口：三个客户端按默认地址接请求，Codex、Antigravity CLI 的地址带不带 /v1 都接，Claude Code 的不带 /v1 不接；
// 模型列表按客户端分写法；密钥按客户端设置的位置读。
func TestClientEntries(t *testing.T) {
	e := newEnv(t, nil)
	for _, c := range []struct {
		path string
		want int
	}{
		{"/responses", http.StatusUnauthorized}, {"/v1/responses", http.StatusUnauthorized},
		{"/chat/completions", http.StatusUnauthorized}, {"/v1/chat/completions", http.StatusUnauthorized},
		{"/v1/messages", http.StatusUnauthorized}, {"/v1/messages/count_tokens", http.StatusUnauthorized},
		{"/messages", http.StatusNotFound}, // Claude Code 自己补 /v1，不带 /v1 的不是入口
	} {
		if code, b := e.do(http.MethodPost, c.path, "", "{}"); code != c.want {
			t.Errorf("POST %s 没带密钥：%d %s，要 %d", c.path, code, b, c.want)
		}
	}
	for _, c := range []struct {
		path   string
		header map[string]string
		want   string
	}{
		{"/models", map[string]string{"Authorization": "Bearer " + clientKey}, `"object":"list"`},
		{"/v1/models", map[string]string{"Authorization": "Bearer " + clientKey, "Originator": "codex_cli_rs"}, `"object":"list"`},
		{"/v1/models", map[string]string{"X-Api-Key": clientKey, "Anthropic-Version": "2023-06-01"}, `"has_more":false`},
	} {
		res, b := e.send(http.MethodGet, c.path, "", "", c.header)
		if res.StatusCode != http.StatusOK || !strings.Contains(b, c.want) {
			t.Errorf("GET %s %v：%d %s，要含 %s", c.path, c.header, res.StatusCode, b, c.want)
		}
	}
	if res, b := e.send(http.MethodGet, "/models", "", "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Errorf("模型列表没带密钥：%d %s", res.StatusCode, b)
	}

	// 客户端设置改了地址：只接 /v1/responses，/responses 不再是入口。
	e2 := newEnvConf(t, nil, true, "clients:\n  codex_cli: {paths: [\"POST /v1/responses\"]}\n")
	if code, b := e2.do(http.MethodPost, "/responses", "", "{}"); code != http.StatusNotFound {
		t.Errorf("改了地址以后 POST /responses：%d %s", code, b)
	}
	if code, b := e2.do(http.MethodPost, "/v1/responses", "", "{}"); code != http.StatusUnauthorized {
		t.Errorf("改了地址以后 POST /v1/responses：%d %s", code, b)
	}
}

// 改客户端的设置（地址）马上生效，类型列表里的地址跟着变；和别的客户端撞了不让存。
func TestClientSettings(t *testing.T) {
	e := newEnv(t, nil)
	base := func() string {
		var d struct{ Settings struct{ Base string } }
		e.get("/api/types/client/codex_cli", &d)
		return d.Settings.Base
	}
	body := `{"settings":{"paths":["POST /v1/responses"]},"base":"` + base() + `","confirm":true}`
	if code, b := e.do(http.MethodPut, "/api/types/client/codex_cli/settings", e.admin, body); code != http.StatusOK {
		t.Fatalf("改地址：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPost, "/responses", "", "{}"); code != http.StatusNotFound {
		t.Errorf("改了地址以后 POST /responses：%d %s", code, b)
	}
	var d struct{ Type struct{ Paths []string } }
	e.get("/api/types/client/codex_cli", &d)
	if strings.Join(d.Type.Paths, ",") != "POST /v1/responses" {
		t.Errorf("现在接的地址：%v", d.Type.Paths)
	}
	bad := `{"settings":{"paths":["POST /v1/chat/completions"]},"base":"` + base() + `","confirm":true}`
	if code, b := e.do(http.MethodPut, "/api/types/client/codex_cli/settings", e.admin, bad); code != http.StatusBadRequest || !strings.Contains(b, "写了两次") {
		t.Errorf("地址撞了：%d %s", code, b)
	}
}

// 请求记录记是哪个客户端的入口收到的。
func TestRequestHarness(t *testing.T) {
	e := newEnv(t, nil)
	send := func(path, body string) {
		t.Helper()
		e.send(http.MethodPost, path, "", body, map[string]string{"Authorization": "Bearer " + clientKey})
	}
	send("/responses", `{"model":"gpt-6.1-sol","input":"hi"}`)
	send("/chat/completions", `{"model":"gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`)
	var rows struct{ Requests []struct{ Harness string } }
	waitFor(t, "请求记录的客户端", func() bool {
		e.get("/api/requests", &rows)
		return len(rows.Requests) > 1 && rows.Requests[0].Harness == "antigravity_cli" && rows.Requests[1].Harness == "codex_cli"
	})
}
