package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"rosetta/account"
	"rosetta/store"
)

// 导入按平台配号：本程序没有的平台、不收这种认证方式的平台不导入；格式按平台补（一种格式的不写，几种的没有时用第一种）；
// 同一个平台里已有同一个 key 的跳过，别的平台有同一个 key 不算。
func TestImportFitsPlatform(t *testing.T) {
	var added []store.Account
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CheckNew = func(context.Context, store.Account, store.Credential, bool) ([]Problem, error) { return nil, nil }
		d.AddAccount = func(_ context.Context, a store.Account, _ store.Credential, _ bool) error {
			added = append(added, a)
			return nil
		}
	})
	key := func(name, platform, protocol, k string) map[string]any {
		return map[string]any{"name": name, "platform": platform, "type": "apikey", "credentials": map[string]any{"api_key": k, "api_protocol": protocol}}
	}
	sub2api, _ := json.Marshal(map[string]any{"accounts": []any{
		key("one", "p1", "", "test-key-9"), key("two", "p1", "responses", "test-key-8"), key("three", "p2", "", "test-key-1"),
		key("dup", "p1", "", "test-key-1"), key("no", "nope", "", "test-key-7")}})
	oauth := []byte(`{"access_token":"test-access","refresh_token":"test-refresh"}`)
	body, _ := json.Marshal(map[string]any{"platform": "p2", "sources": []importSource{{Name: "s", Data: sub2api}, {Name: "r.json", Data: oauth}}})
	var rep importReply
	raw := u.do(http.MethodPost, "/api/accounts/import", string(body), http.StatusOK, &rep)
	if strings.Contains(raw, "test-") || strings.Contains(raw, `"plugin"`) {
		t.Fatalf("回复：%s", raw)
	}
	var got []string
	for _, r := range rep.Rows {
		got = append(got, fmt.Sprintf("%s %s %s", r.Platform, r.Action, r.Reason))
	}
	want := "p1 add \np1 add \np2 add \np1 skip 已有相同 API Key 的账号 a1\nnope fail 暂不支持平台 nope\np2 fail 平台 平台二 不支持 oauth 账号"
	if strings.Join(got, "\n") != want {
		t.Errorf("结果：\n%s\n要\n%s", strings.Join(got, "\n"), want)
	}
	got = nil
	for _, a := range added {
		got = append(got, a.ID+"/"+a.Platform+"/"+a.Format)
	}
	if s := strings.Join(got, " "); s != "one/p1/chat two/p1/claude three/p2/" {
		t.Errorf("写库的号：%s", s)
	}
}

// 平台和认证方式建号后不能改；加号要写平台；当场查写了平台是新号、没写是改号。
func TestAccountPlatform(t *testing.T) {
	var checked, added string
	u := newUnit(t, unitYAML, func(d *Deps) {
		d.CheckNew = func(_ context.Context, a store.Account, _ store.Credential, _ bool) ([]Problem, error) {
			checked = "new " + a.ID + " " + a.Platform + " " + string(a.Auth)
			return []Problem{{Field: "platform", Message: "x"}}, nil
		}
		d.CheckChange = func(_ context.Context, id string, _ store.AccountChange) ([]Problem, error) {
			checked = "change " + id
			return nil, nil
		}
		d.AddAccount = func(_ context.Context, a store.Account, _ store.Credential, _ bool) error {
			added = a.ID + " " + a.Platform + " " + string(a.Auth)
			return nil
		}
	})
	for _, b := range []string{`{"platform":"p2"}`, `{"auth":"oauth"}`} {
		u.do(http.MethodPatch, "/api/accounts/a1", b, http.StatusBadRequest, nil)
	}
	u.do(http.MethodPost, "/api/accounts", `{"id":"n1","credentials":"{\"api_key\":\"test-key\"}"}`, http.StatusBadRequest, nil)
	u.do(http.MethodPost, "/api/accounts", `{"id":"n1","platform":"p2","credentials":"{\"api_key\":\"test-key\"}"}`, http.StatusCreated, nil)
	if want := "n1 p2 " + string(account.AuthAPIKey); added != want {
		t.Errorf("加号：%q，要 %q", added, want)
	}
	var r checkResult
	u.do(http.MethodPost, "/api/accounts/check", `{"id":"n1","platform":"p2","auth":"apikey"}`, http.StatusOK, &r)
	if r.OK || checked != "new n1 p2 apikey" {
		t.Errorf("查新号：%+v %q", r, checked)
	}
	u.do(http.MethodPost, "/api/accounts/check", `{"id":"a1","note":"x"}`, http.StatusOK, &r)
	if checked != "change a1" {
		t.Errorf("查改号：%q", checked)
	}
	raw := u.do(http.MethodGet, "/api/accounts", "", http.StatusOK, nil)
	if !strings.Contains(raw, `"id":"a1","platform":"p1","preset":"","auth":"apikey","billing":"metered"`) || strings.Contains(raw, `"legacy"`) || strings.Contains(raw, `"plugin"`) {
		t.Errorf("账号列表：%s", raw)
	}
}
