package admin_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// 测试连接 POST /admin/api/accounts/{id}/test：要登录；没有的号回 404；上游不通（假服务的回复排空了，回 500）照样回 200，
// ok 为假，带状态码、错误原文、怎么处理；请求记录里能看到这一条、标成测试；统计照常算它。
// 4 个插件通、不通的路径在 app 的 conntest_test.go。
func TestTestEndpoint(t *testing.T) {
	e := newEnv(t, nil)
	if code, _ := e.do(http.MethodPost, "/admin/api/accounts/cx01/test", "", ""); code != http.StatusUnauthorized {
		t.Fatalf("没登录：%d", code)
	}
	if code, b := e.do(http.MethodPost, "/admin/api/accounts/nope/test", e.admin, ""); code != http.StatusNotFound {
		t.Fatalf("没有的号：%d %s", code, b)
	}
	code, b := e.do(http.MethodPost, "/admin/api/accounts/cx01/test", e.admin, `{"model":"gpt-6.1-sol"}`)
	var res struct {
		OK        bool   `json:"ok"`
		Model     string `json:"model"`
		Status    int    `json:"status"`
		Error     string `json:"error"`
		Action    string `json:"action"`
		RequestID string `json:"request_id"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(b), &res) != nil || res.OK || res.Status != 500 || res.Model != "gpt-6.1-sol" ||
		!strings.Contains(res.Error, "假服务的回复排空了") || res.Action == "" || res.RequestID == "" {
		t.Fatalf("不通：%d %s", code, b)
	}
	var rows struct {
		Requests []struct {
			RequestID string `json:"request_id"`
			Test      bool   `json:"test"`
		} `json:"requests"`
	}
	waitFor(t, "请求记录里有这一条", func() bool {
		e.get("/admin/api/requests", &rows)
		return len(rows.Requests) > 0 && rows.Requests[0].RequestID == res.RequestID
	})
	if !rows.Requests[0].Test || rows.Requests[1].Test {
		t.Fatalf("要标成测试：%+v", rows.Requests)
	}
	count := func(q string) int {
		var s struct {
			Total struct {
				Requests int `json:"requests"`
			} `json:"total"`
		}
		e.get("/admin/api/stats?by=account&range=today"+q, &s)
		return s.Total.Requests
	}
	if got := count(""); got < 1 {
		t.Fatalf("统计照常算测试请求：算到 %d", got)
	}
}

// waitFor 等 cond 成立，最多 5 秒（请求记录是异步写的）。
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); {
		if time.Now().After(deadline) {
			t.Fatalf("等了 5 秒还没有：%s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
