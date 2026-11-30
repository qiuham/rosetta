package admin_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 客户端插件的入口（docs/plan-inbound.md）：内置的三个客户端插件按默认地址接请求，Codex、OpenAI 兼容的地址带不带 /v1 都接，
// Claude 的不带 /v1 不接；模型列表按客户端分写法；密钥按插件设置的位置读。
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

	// 插件设置改了地址：只接 /v1/responses，/responses 不再是入口。
	e2 := newEnvConf(t, nil, true, "  codex_cli: {paths: [\"POST /v1/responses\"]}\n")
	if code, b := e2.do(http.MethodPost, "/responses", "", "{}"); code != http.StatusNotFound {
		t.Errorf("改了地址以后 POST /responses：%d %s", code, b)
	}
	if code, b := e2.do(http.MethodPost, "/v1/responses", "", "{}"); code != http.StatusUnauthorized {
		t.Errorf("改了地址以后 POST /v1/responses：%d %s", code, b)
	}
}

// 客户端插件在插件页：状态带种类 client，详情页有它的客户端转换器的选项、没有宿主的键；改设置（地址）马上生效，地址撞了不让存。
func TestClientPluginSettings(t *testing.T) {
	e := newEnv(t, nil)
	id := clientPluginID(t, e, "Codex")
	d := pluginDetailOf(t, e, id)
	if len(d.HostSchema.Properties) != 0 || len(d.Converters) != 1 || d.Converters[0].Name != "codex_cli" {
		t.Fatalf("详情：%+v", d)
	}
	body := `{"settings":{"paths":["POST /v1/responses"]},"base":"` + d.Settings.Base + `","confirm":true}`
	if code, b := e.do(http.MethodPut, "/api/plugins/"+id+"/settings", e.admin, body); code != http.StatusOK {
		t.Fatalf("改地址：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPost, "/responses", "", "{}"); code != http.StatusNotFound {
		t.Errorf("改了地址以后 POST /responses：%d %s", code, b)
	}
	d = pluginDetailOf(t, e, id)
	bad := `{"settings":{"paths":["POST /v1/chat/completions"]},"base":"` + d.Settings.Base + `","confirm":true}`
	if code, b := e.do(http.MethodPut, "/api/plugins/"+id+"/settings", e.admin, bad); code != http.StatusBadRequest || !strings.Contains(b, "写了两次") {
		t.Errorf("地址撞了：%d %s", code, b)
	}
}

// clientPluginID 查插件列表：内置的三个客户端插件种类是 client，上游插件是 upstream；返回名称是 name 的插件编号。
func clientPluginID(t *testing.T, e *env, name string) string {
	t.Helper()
	code, b := e.do(http.MethodGet, "/api/plugins", e.admin, "")
	var list struct {
		States []struct{ ID, Kind, Name string } `json:"states"`
	}
	must(t, json.Unmarshal([]byte(b), &list))
	kinds, id := map[string]string{}, ""
	for _, s := range list.States {
		kinds[s.Name] = s.Kind
		if s.Name == name {
			id = s.ID
		}
	}
	if code != http.StatusOK || kinds["Codex"] != "client" || kinds["Claude Code"] != "client" || kinds["OpenAI 兼容"] != "client" || kinds["OpenAI"] != "upstream" {
		t.Fatalf("插件列表：%d 种类 %v", code, kinds)
	}
	return id
}

// clientDetail 是 GET /api/plugins/{id} 里这个测试看的几项。
type clientDetail struct {
	HostSchema struct {
		Properties map[string]any `json:"properties"`
	} `json:"host_schema"`
	Converters []struct{ Name string } `json:"converters"`
	Settings   struct{ Base string }   `json:"settings"`
}

func pluginDetailOf(t *testing.T, e *env, id string) clientDetail {
	t.Helper()
	code, b := e.do(http.MethodGet, "/api/plugins/"+id, e.admin, "")
	var d clientDetail
	must(t, json.Unmarshal([]byte(b), &d))
	if code != http.StatusOK {
		t.Fatalf("详情：%d %s", code, b)
	}
	return d
}

// 客户端目录（用户 11-30 定）：GET /api/harnesses 列出客户端和接它的插件吃的格式；请求记录记是哪个客户端发的
// （按 User-Agent 认，插件只适用一个客户端时认不出也记它）；插件页改了适用客户端马上按新的认。
func TestHarnesses(t *testing.T) {
	e := newEnv(t, nil)
	var hs struct {
		Harnesses []struct{ Name, Format string } `json:"harnesses"`
	}
	e.get("/api/harnesses", &hs)
	formats := map[string]string{}
	for _, h := range hs.Harnesses {
		formats[h.Name] = h.Format
	}
	if formats["claude_code"] != "claude" || formats["codex"] != "responses" || formats["cursor"] != "chat" || formats["gemini_cli"] != "" {
		t.Fatalf("客户端目录：%+v", hs.Harnesses)
	}
	send := func(path, ua, body string) {
		t.Helper()
		e.send(http.MethodPost, path, "", body, map[string]string{"Authorization": "Bearer " + clientKey, "User-Agent": ua})
	}
	chat := `{"model":"gpt-6.1-sol","messages":[{"role":"user","content":"hi"}]}`
	send("/responses", "codex_cli_rs/0.172.0 (Linux)", `{"model":"gpt-6.1-sol","input":"hi"}`)
	send("/chat/completions", "opencode/1.0", chat)
	send("/chat/completions", "curl/8.0", chat) // OpenAI 兼容适用三个客户端：认不出
	wantHarnesses(t, e, "", "opencode", "codex")

	id := clientPluginID(t, e, "OpenAI 兼容")
	if code, b := e.do(http.MethodPatch, "/api/plugins/"+id, e.admin, `{"harnesses":["cursor"]}`); code != http.StatusOK {
		t.Fatalf("改适用客户端：%d %s", code, b)
	}
	send("/chat/completions", "curl/8.0", chat) // 只适用 Cursor 了：认不出也记它
	wantHarnesses(t, e, "cursor", "", "opencode", "codex")
	if code, b := e.do(http.MethodPatch, "/api/plugins/"+id, e.admin, `{"harnesses":["nope"]}`); code != http.StatusBadRequest {
		t.Errorf("目录里没有的客户端：%d %s", code, b)
	}
}

// wantHarnesses 等请求记录（新的在前）的客户端是 want（只看最新的 len(want) 条，不算种子数据）。
func wantHarnesses(t *testing.T, e *env, want ...string) {
	t.Helper()
	var rows struct {
		Requests []struct {
			Harness string `json:"harness"`
			Test    bool   `json:"test"`
		} `json:"requests"`
	}
	var got []string
	waitFor(t, "请求记录的客户端", func() bool {
		e.get("/api/requests", &rows)
		got = got[:0]
		for i := 0; i < len(want) && i < len(rows.Requests); i++ {
			got = append(got, rows.Requests[i].Harness)
		}
		return strings.Join(got, ",") == strings.Join(want, ",")
	})
}
