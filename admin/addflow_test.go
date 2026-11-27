package admin_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

type checkResult struct {
	OK       bool
	Problems []struct{ Field, Message string }
}

// check 发一次 POST /accounts/check，要 200。
func (e *env) check(body string) checkResult {
	e.t.Helper()
	code, b := e.do(http.MethodPost, "/admin/api/accounts/check", e.admin, body)
	if code != http.StatusOK {
		e.t.Fatalf("check %s：%d %s", body, code, b)
	}
	var r checkResult
	must(e.t, json.Unmarshal([]byte(b), &r))
	return r
}

// fields 是有问题的项，用逗号连起来。
func (r checkResult) fields() string {
	var out []string
	for _, p := range r.Problems {
		out = append(out, p.Field)
	}
	return strings.Join(out, ",")
}

// 当场查（新号）：名字查重、名字写法、代理写法、号的设置，按项报；都对时 ok。不写库。
func TestCheckNewAccount(t *testing.T) {
	e := newEnv(t, nil)
	cases := map[string]string{
		`{"id":"cx01","plugin":"p_a00002"}`:                                                     "id",
		`{"id":"cx 3","plugin":"p_a00002"}`:                                                     "id",
		`{"id":"cx03","plugin":"p_a00002","proxy":"127.0.0.1:1080"}`:                            "proxy",
		`{"id":"cx03","plugin":"p_a00002","options":"model_mapp: {}"}`:                          "options",
		`{"id":"cx03","plugin":"p_a00002","auth":"apikey"}`:                                     "plugin",
		`{"id":"ds01","plugin":"p_a00004","auth":"apikey"}`:                                     "plugin",
		`{"id":"ds01","plugin":"p_a00004","auth":"apikey","format":"claude","platform":"kimi"}`: "platform",
		`{"id":"ds01","plugin":"p_a00004","auth":"apikey","format":"claude","platform":"nope"}`: "platform",
		`{"id":"cx03","plugin":"p_a00002","platform":"anthropic"}`:                              "platform",
		`{"id":"cx03","plugin":"p_a00002","max_concurrency":-1}`:                                "max_concurrency",
		`{"id":"cx03","plugin":"p_a00002","headers":{"Authorization":"x"}}`:                     "headers",
	}
	for body, want := range cases {
		if r := e.check(body); r.OK || r.fields() != want {
			t.Errorf("%s：%+v，要只有 %s 有问题", body, r, want)
		}
	}
	// 插件有这个格式的默认地址，号上不写地址、不写平台（插件只适用一个平台）也行。
	for _, f := range []string{"chat", "claude", "responses"} {
		if r := e.check(`{"id":"ds01","plugin":"p_a00004","auth":"apikey","format":"` + f + `"}`); !r.OK {
			t.Errorf("%s 格式有默认地址：%+v", f, r)
		}
	}
	r := e.check(`{"id":"cx03","plugin":"p_a00002","proxy":"socks5://127.0.0.1:1080","options":"{\"model_map\":{\"claude-*\":\"gpt-6.1-sol\"}}"}`)
	if !r.OK || len(r.Problems) != 0 {
		t.Fatalf("都对：%+v", r)
	}
	if as, _ := e.st.Accounts(context.Background()); len(as) != 2 {
		t.Fatalf("查不该写库：%d 个号", len(as))
	}
}

// 当场查（已有的号，设置对话框保存前）：和 PATCH 同一套检查，不写库；没有的号 404。
func TestCheckChange(t *testing.T) {
	e := newEnv(t, nil)
	if r := e.check(`{"id":"cx02","options":"nope: 1"}`); r.OK || r.fields() != "options" {
		t.Fatalf("写错的设置：%+v", r)
	}
	if r := e.check(`{"id":"cx02","priority":5,"options":"model_map: {a: b}"}`); !r.OK {
		t.Fatalf("对的改动：%+v", r)
	}
	if as, _ := e.st.Accounts(context.Background()); as[1].Priority != 0 || as[1].Options != "" {
		t.Fatalf("查不该写库：%+v", as[1])
	}
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/check", e.admin, `{"id":"cx09","priority":1}`); code != http.StatusNotFound {
		t.Fatalf("没有的号：%d", code)
	}
}

// 重新拉一个号的清单：只拉这个号；号的列表里看得到拉的时刻；没有的号 404。
func TestSyncAccount(t *testing.T) {
	e := newEnv(t, nil)
	var m struct {
		FetchedAt *string `json:"fetched_at"`
		Models    []struct{ Slug string }
	}
	code, raw := e.do(http.MethodPost, "/admin/api/accounts/cx01/sync", e.admin, "")
	must(t, json.Unmarshal([]byte(raw), &m))
	if code != http.StatusOK || m.FetchedAt == nil || len(m.Models) == 0 {
		t.Fatalf("拉 cx01：%d %s", code, raw)
	}
	var l struct {
		Accounts []struct {
			ID        string
			Models    int
			FetchedAt *string `json:"models_fetched_at"`
		}
	}
	e.get("/admin/api/accounts", &l)
	if l.Accounts[0].FetchedAt == nil || l.Accounts[0].Models == 0 || l.Accounts[1].FetchedAt != nil {
		t.Fatalf("只拉 cx01：%+v", l)
	}
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/cx09/sync", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("没有的号：%d", code)
	}
	// 刚加的号马上能拉（加号对话框的结果页紧接着拉）：先追上快照。
	add := `{"id":"cx03","plugin":"p_a00002","credentials":"{\"access_token\":\"test-access-x\",\"refresh_token\":\"test-refresh-x\"}"}`
	if code, b := e.do(http.MethodPost, "/admin/api/accounts", e.admin, add); code != http.StatusCreated {
		t.Fatalf("加号：%d %s", code, b)
	}
	code, raw = e.do(http.MethodPost, "/admin/api/accounts/cx03/sync", e.admin, "")
	m.FetchedAt = nil
	must(t, json.Unmarshal([]byte(raw), &m))
	if code != http.StatusOK || m.FetchedAt == nil {
		t.Fatalf("刚加的号：%d %s", code, raw)
	}
}

// 号的列表带解开的设置和“改了哪几项”。
func TestAccountOverrides(t *testing.T) {
	e := newEnv(t, nil)
	if code, raw := e.do(http.MethodPatch, "/admin/api/accounts/cx02", e.admin,
		`{"options":"model_map: {a: b}\nexclude_models: [x]","headers":{"X-A":"1"},"max_concurrency":3}`); code != http.StatusNoContent {
		t.Fatalf("改：%d %s", code, raw)
	}
	var l struct {
		Accounts []struct {
			Overrides []string
			Settings  map[string]any
		}
	}
	e.get("/admin/api/accounts", &l)
	if got := strings.Join(l.Accounts[1].Overrides, ","); got != "exclude_models,headers,max_concurrency,model_map" {
		t.Errorf("cx02 改了：%s", got)
	}
	if mm, _ := l.Accounts[1].Settings["model_map"].(map[string]any); mm["a"] != "b" {
		t.Errorf("cx02 的设置：%+v", l.Accounts[1].Settings)
	}
	if len(l.Accounts[0].Overrides) != 0 || l.Accounts[0].Settings != nil {
		t.Errorf("cx01 没改：%+v", l.Accounts[0])
	}
}

// 批量改优先级、代理：和改一个号同一套检查，代理写错的每个号都失败、不写。
func TestBatchPriorityProxy(t *testing.T) {
	e := newEnv(t, nil)
	if rs := e.batch(`{"ids":["cx01","cx02"],"action":"priority","priority":7}`); len(rs) != 2 || !rs[0].OK || !rs[1].OK {
		t.Fatalf("改优先级：%+v", rs)
	}
	if rs := e.batch(`{"ids":["cx01"],"action":"proxy","proxy":"ftp://x"}`); len(rs) != 1 || rs[0].OK || !strings.Contains(rs[0].Error, "代理") {
		t.Fatalf("代理写错：%+v", rs)
	}
	if rs := e.batch(`{"ids":["cx01"],"action":"proxy","proxy":"socks5://127.0.0.1:1080"}`); !rs[0].OK {
		t.Fatalf("改代理：%+v", rs)
	}
	as, _ := e.st.Accounts(context.Background())
	if as[0].Priority != 7 || as[1].Priority != 7 || as[0].Proxy != "socks5://127.0.0.1:1080" || as[1].Proxy != "" {
		t.Fatalf("改以后：%+v", as)
	}
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/batch", e.admin, `{"ids":["cx01"],"action":"priority"}`); code != http.StatusBadRequest {
		t.Fatalf("没写 priority：%d", code)
	}
}

// 推荐映射：号拉到清单前用插件的起点表（antigravity 有，codex 没有），拉到以后按清单算；没有的插件、号 404，号不是这个插件的 400。
func TestSuggestedMap(t *testing.T) {
	e := newEnv(t, nil)
	type body struct {
		Plugin, Account, Source string
		Models                  int
		Map                     map[string]string
	}
	var b body
	e.get("/admin/api/suggested-map?plugin=p_a00003", &b)
	if b.Source != "default" || b.Map["claude-opus-5-5"] != "claude-opus-5-5-high" || b.Map["gpt-6"] != "" {
		t.Fatalf("起点表：%+v", b)
	}
	b = body{}
	e.get("/admin/api/suggested-map?plugin=p_a00002&account=cx01", &b)
	if b.Source != "none" || b.Map == nil || len(b.Map) != 0 || b.Account != "cx01" {
		t.Fatalf("codex 没有起点表、cx01 还没清单：%+v", b)
	}
	if code, raw := e.do(http.MethodPost, "/admin/api/accounts/cx01/sync", e.admin, ""); code != http.StatusOK {
		t.Fatalf("拉清单：%d %s", code, raw)
	}
	e.get("/admin/api/suggested-map?plugin=p_a00002&account=cx01", &b)
	if b.Source != "models" || b.Models == 0 || b.Map == nil {
		t.Fatalf("按清单：%+v", b)
	}
	for path, want := range map[string]int{
		"/admin/api/suggested-map":                              http.StatusBadRequest,
		"/admin/api/suggested-map?plugin=nope":                  http.StatusNotFound,
		"/admin/api/suggested-map?plugin=p_a00002&account=cx09": http.StatusNotFound,
		"/admin/api/suggested-map?plugin=p_a00003&account=cx01": http.StatusBadRequest,
	} {
		if code, raw := e.do(http.MethodGet, path, e.admin, ""); code != want {
			t.Errorf("%s：%d %s，要 %d", path, code, raw, want)
		}
	}
}
