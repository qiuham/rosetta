package admin_test

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestPlanEndpoint（v4-plans）：没查过额度时号的 plan 是空串、plan_at 是 null；查过以后是插件认出的显示名（假上游 plan_type plus → Plus）。
func TestPlanEndpoint(t *testing.T) {
	e := newEnv(t, nil)
	if _, b := e.do(http.MethodGet, "/admin/api/accounts", e.admin, ""); !strings.Contains(b, `"plan":"","plan_at":null`) {
		t.Fatalf("没查过：%s", b)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/probe", e.admin, ""); code != http.StatusOK {
		t.Fatalf("查额度：%d %s", code, b)
	}
	var b string
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, b = e.do(http.MethodGet, "/admin/api/accounts", e.admin, ""); strings.Contains(b, `"plan":"Plus","plan_at":"`) {
			return
		}
	}
	t.Fatalf("查过以后：%s", b)
}
