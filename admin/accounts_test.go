package admin_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 一个号的模型清单：只读 catalog 已有的，不去上游拉；同步以前是空的，同步以后有；没有的号 404。
func TestAccountModels(t *testing.T) {
	e := newEnv(t, nil)
	type body struct {
		Account   string
		FetchedAt *string `json:"fetched_at"`
		Error     string
		Models    []struct{ Slug string }
	}
	var before body
	raw := e.get("/admin/api/accounts/cx01/models", &before)
	if before.Account != "cx01" || before.FetchedAt != nil || before.Models == nil || len(before.Models) != 0 {
		t.Fatalf("同步前（不该去上游拉）：%s", raw)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/sync", e.admin, ""); code != http.StatusOK {
		t.Fatalf("同步：%d %s", code, b)
	}
	var after body
	raw = e.get("/admin/api/accounts/cx01/models", &after)
	if after.FetchedAt == nil || len(after.Models) == 0 || after.Models[0].Slug == "" {
		t.Fatalf("同步后：%s", raw)
	}
	if code, _ := e.do(http.MethodGet, "/admin/api/accounts/cx09/models", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("没有的号：%d", code)
	}
}

// batchItem 是账号列表里批量测试要看的几项。
type batchItem struct {
	ID             string
	Enabled        bool
	Paused         bool   `json:"paused"`
	DisabledReason string `json:"disabled_reason"`
	Cooldown       *struct{ Until string }
}

type batchResult struct {
	ID    string
	OK    bool
	Error string
}

// batch 发一次批量操作，要 200，返回每个号的结果。
func (e *env) batch(body string) []batchResult {
	e.t.Helper()
	code, b := e.do(http.MethodPost, "/admin/api/accounts/batch", e.admin, body)
	if code != http.StatusOK {
		e.t.Fatalf("%s：%d %s", body, code, b)
	}
	var r struct{ Results []batchResult }
	must(e.t, json.Unmarshal([]byte(b), &r))
	return r.Results
}

// accountMap 读账号列表，按编号放。
func (e *env) accountMap() map[string]batchItem {
	var b struct{ Accounts []batchItem }
	e.get("/admin/api/accounts", &b)
	out := map[string]batchItem{}
	for _, a := range b.Accounts {
		out[a.ID] = a
	}
	return out
}

// 批量停用：每个号的结果分开回；没有的号只让它自己失败；重复的编号只做一次；人工停用的号是暂停（paused），不回停用原因。
func TestBatchAccounts(t *testing.T) {
	e := newEnv(t, nil)
	rs := e.batch(`{"ids":["cx01","cx02","cx09","cx01"],"action":"disable"}`)
	if len(rs) != 3 || !rs[0].OK || !rs[1].OK || rs[2].OK || rs[2].ID != "cx09" || !strings.Contains(rs[2].Error, "不存在") {
		t.Fatalf("停用：%+v", rs)
	}
	if l := e.accountMap(); l["cx01"].Enabled || l["cx02"].Enabled || !l["cx01"].Paused || l["cx01"].DisabledReason != "" {
		t.Fatalf("停用以后：%+v", l)
	}
}

// 批量启用和 PATCH 一样撤掉冷却、清停用原因，只动点了名的号；批量删号。
func TestBatchEnableDelete(t *testing.T) {
	e := newEnv(t, nil)
	e.batch(`{"ids":["cx01","cx02"],"action":"disable"}`)
	if rs := e.batch(`{"ids":["cx02"],"action":"enable"}`); len(rs) != 1 || !rs[0].OK {
		t.Fatalf("启用：%+v", rs)
	}
	if l := e.accountMap(); !l["cx02"].Enabled || l["cx02"].DisabledReason != "" || l["cx02"].Cooldown != nil || l["cx01"].Enabled {
		t.Fatalf("启用 cx02 以后（cx01 还停着，cx02 的冷却撤掉）：%+v", l)
	}
	if rs := e.batch(`{"ids":["cx01"],"action":"delete"}`); len(rs) != 1 || !rs[0].OK {
		t.Fatalf("删号：%+v", rs)
	}
	if l := e.accountMap(); len(l) != 1 {
		t.Fatalf("删号以后：%+v", l)
	}
}

// 批量操作写错 action（sync 不在批量里，同步清单用 POST /sync）、空列表、不是 JSON 回 400，什么都不改。
func TestBatchAccountsBadBody(t *testing.T) {
	e := newEnv(t, nil)
	for _, body := range []string{`{"ids":["cx02"],"action":"sync"}`, `{"ids":[],"action":"disable"}`, `{"ids":[""],"action":"disable"}`, `not json`} {
		if code, b := e.do(http.MethodPost, "/admin/api/accounts/batch", e.admin, body); code != http.StatusBadRequest {
			t.Errorf("%s：%d %s", body, code, b)
		}
	}
	if l := e.accountMap(); !l["cx01"].Enabled || !l["cx02"].Enabled {
		t.Fatalf("写错的批量不该改号：%+v", l)
	}
}

// 改自己的密码：要验旧密码；改完这个用户的全部会话失效，新密码能登录、旧密码不能；
// 旧密码不对回 403 且会话还在；新密码太短回 400；连续错 5 次锁住回 429。
func TestChangeMyPassword(t *testing.T) {
	e := newEnv(t, nil)
	other := e.login("boss", adminPassword) // 同一个人的另一个会话
	const newPassword = "test-new-password-1"
	put := func(session, old, pw string) (int, string) {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"old_password": old, "password": pw})
		return e.do(http.MethodPut, "/admin/api/me/password", session, string(b))
	}
	if code, b := put(e.admin, "wrong-password-xx", newPassword); code != http.StatusForbidden || !strings.Contains(b, "当前密码错误") {
		t.Fatalf("旧密码不对：%d %s", code, b)
	}
	if code, b := put(e.admin, adminPassword, ""); code != http.StatusBadRequest || !strings.Contains(b, "请输入密码") {
		t.Fatalf("新密码太短：%d %s", code, b)
	}
	if code, _ := e.do(http.MethodGet, "/admin/api/whoami", e.admin, ""); code != http.StatusOK {
		t.Fatalf("没改成时会话还在：%d", code)
	}
	if code, b := put(e.admin, adminPassword, newPassword); code != http.StatusNoContent {
		t.Fatalf("改密码：%d %s", code, b)
	}
	for _, s := range []string{e.admin, other} {
		if code, _ := e.do(http.MethodGet, "/admin/api/whoami", s, ""); code != http.StatusUnauthorized {
			t.Fatalf("改完旧会话应失效：%d", code)
		}
	}
	if res, _, _ := e.tryLogin("boss", adminPassword); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("旧密码还能登录：%d", res.StatusCode)
	}
	s := e.login("boss", newPassword)
	if code, _ := e.do(http.MethodPut, "/admin/api/me/password", "", `{}`); code != http.StatusUnauthorized {
		t.Fatalf("没登录：%d", code)
	}
	for range 5 {
		put(s, "wrong-password-xx", "test-new-password-2")
	}
	if code, b := put(s, newPassword, "test-new-password-2"); code != http.StatusTooManyRequests {
		t.Fatalf("连续错 5 次以后应锁住：%d %s", code, b)
	}
}
