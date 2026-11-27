package admin_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// 手动查额度 POST /admin/api/accounts/{id}/probe：要登录；不在用的号回 400。Codex 登录号（cx01）能查：发 wham/usage，
// 假服务回 fakecodex.WhamUsage，正文里是读出的窗口（带 scope）。别的路径在 app 的 TestAnthropicProbe、TestQuotaQuery*。
func TestProbeEndpoint(t *testing.T) {
	e := newEnv(t, nil)
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/cx01/probe", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("没登录：%d", code)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/nope/probe", e.admin, ""); code != http.StatusBadRequest || !strings.Contains(b, "查询额度") {
		t.Errorf("nope：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/probe", e.admin, ""); code != http.StatusOK ||
		!strings.Contains(b, `{"scope":"","minutes":300,"used_percent":42,`) {
		t.Errorf("cx01：%d %s", code, b)
	}
}

// 重置卡 POST /admin/api/accounts/{id}/use-card：要登录；不在用的号回 400；查过额度以后号卡片上有卡数、最早到期、点数余额
// （卡的编号不给网页）；用卡回结果。假服务回 fakecodex.ResetCredits（两张能用的）、默认的用卡结果 reset。
func TestUseCardEndpoint(t *testing.T) {
	e := newEnv(t, nil)
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/cx01/use-card", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("没登录：%d", code)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/use-card", e.admin, ""); code != http.StatusBadRequest || !strings.Contains(b, "重置卡") {
		t.Errorf("没查过卡：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/probe", e.admin, ""); code != http.StatusOK || strings.Contains(b, "cards_error") {
		t.Fatalf("查额度：%d %s", code, b)
	}
	want := `"credits":{"cards":2,"cards_expire_at":"2026-12-02T06:34:30+08:00",`
	var b string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, b = e.do(http.MethodGet, "/admin/api/accounts", e.admin, ""); strings.Contains(b, want) {
			break
		}
	}
	if !strings.Contains(b, want) || !strings.Contains(b, `"balance":null,`) || strings.Contains(b, "cr_soon") {
		t.Fatalf("号卡片：%s", b)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/use-card", e.admin, ""); code != http.StatusOK || b != `{"result":"reset","unknown":false}`+"\n" {
		t.Errorf("用卡：%d %q", code, b)
	}
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/nope/use-card", e.admin, ""); code != http.StatusBadRequest {
		t.Errorf("nope：%d", code)
	}
}
