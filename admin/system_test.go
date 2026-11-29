package admin_test

import (
	"net/http"
	"strings"
	"testing"
)

// 版本号：登录的人都能看；源码编的（仓库里的 version.txt 是 dev）装法是 source，不能在网页上更新、回退，回 400 说用 git pull；
// 测试里不是主进程起的工作进程，不能在网页上重启（409）。检查更新要连 GitHub，这里不测（selfupdate 的测试用本机的假 GitHub）。
func TestSystem(t *testing.T) {
	e := newEnv(t, nil)
	var v struct{ Version, Install string }
	e.get("/admin/api/system/version", &v)
	if v.Version != "dev" || v.Install != "source" {
		t.Fatalf("版本号：%+v", v)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/system/update", e.admin, ""); code != http.StatusBadRequest || !strings.Contains(b, "git pull") {
		t.Fatalf("源码编的不能一键更新：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/system/rollback", e.admin, `{"version":"v0.1.4"}`); code != http.StatusBadRequest || !strings.Contains(b, "git pull") {
		t.Fatalf("源码编的不能回退：%d %s", code, b)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/system/restart", e.admin, ""); code != http.StatusConflict || !strings.Contains(b, "手动重启") {
		t.Fatalf("不是工作进程不能重启：%d %s", code, b)
	}
	if code, _ := e.do(http.MethodPost, "/admin/api/system/update", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("没登录：%d", code)
	}
}
