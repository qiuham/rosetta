package admin_test

import (
	"net/http"
	"strings"
	"testing"
)

// refreshItem 是号列表里刷新令牌的几项。
type refreshItem struct {
	ID              string
	CredentialState string  `json:"credential_state"`
	RefreshedAt     *string `json:"refreshed_at"`
	RefreshError    string  `json:"refresh_error"`
	NextRefreshAt   *string `json:"next_refresh_at"`
}

// refreshItems 读号列表，按号的名字。
func (e *env) refreshItems() map[string]refreshItem {
	e.t.Helper()
	var b struct{ Accounts []refreshItem }
	e.get("/admin/api/accounts", &b)
	m := map[string]refreshItem{}
	for _, a := range b.Accounts {
		m[a.ID] = a
	}
	return m
}

func str(p *string) string {
	if p == nil {
		return "null"
	}
	return *p
}

// 手动刷新令牌 POST /admin/api/accounts/{id}/refresh 和号列表里的刷新状态。
// 假 Codex 的刷新接口没排回复时回 500：Codex 的 refresh token 只能用一次，结果不明，号写 needs_human，原因记下。
// 刷新成功、后台刷新的路径在 app 的 TestRefreshTokens 和 executor/oauth 的测试里。
func TestRefreshEndpoint(t *testing.T) {
	e := newEnv(t, nil)
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/cx01/refresh", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("没登录：%d", code)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/nope/refresh", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("没有的号：%d %s", code, b)
	}
	// 令牌 11:30（北京时间）过期，Codex 提前 3 分钟刷。
	if a := e.refreshItems()["cx01"]; a.RefreshedAt != nil || a.RefreshError != "" || str(a.NextRefreshAt) != "2026-11-20T11:27:00+08:00" {
		t.Fatalf("刷新以前：%+v", a)
	}
	code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/refresh", e.admin, "")
	if code != http.StatusOK || b != `{"ok":false,"error":"刷新接口错误：500"}`+"\n" {
		t.Fatalf("刷新失败要回 200 和原因：%d %s", code, b)
	}
	a := e.refreshItems()["cx01"]
	if a.CredentialState != "needs_human" || str(a.RefreshedAt) != "2026-11-20T10:30:00+08:00" ||
		a.RefreshError != "刷新接口错误：500" || a.NextRefreshAt != nil {
		t.Fatalf("刷新失败以后：%+v", a)
	}
}

// 批量 action refresh：停用的号不能刷（单个回 400）；要重新登录的号写原因；没有的号写“没有这个号”。
func TestRefreshBatch(t *testing.T) {
	e := newEnv(t, nil)
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/refresh", e.admin, ""); code != http.StatusOK {
		t.Fatalf("先让 cx01 刷失败一次：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPatch, "/admin/api/accounts/cx02", e.admin, `{"enabled":false}`); code != http.StatusNoContent {
		t.Fatalf("停用：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/cx02/refresh", e.admin, ""); code != http.StatusBadRequest {
		t.Fatalf("停用的号：%d %s", code, b)
	}
	rs := e.batch(`{"ids":["cx02","cx01","nope"],"action":"refresh"}`)
	want := map[string]string{"cx02": "账号已停用或不是 OAuth 账号", "cx01": "需要重新授权", "nope": "账号不存在"}
	if len(rs) != 3 {
		t.Fatalf("批量结果：%+v", rs)
	}
	for _, r := range rs {
		if r.OK || r.Error != want[r.ID] || strings.Contains(r.Error, "test-") {
			t.Errorf("批量 %s：%+v，要 %q", r.ID, r, want[r.ID])
		}
	}
}
