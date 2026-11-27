package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"rosetta/store"
)

// 测试连接（暂定名）：POST /admin/api/accounts/{id}/test，在指定的号上发一条最小的请求，当场看通不通。
// 照 sub2api 的 POST /admin/accounts/:id/test（backend/internal/server/routes/admin.go:398，
// service/account_test_service.go:361 TestAccountConnection）和 CPA 网页的连通性测试（useConnectivityTest.ts:229-298：
// 发 "Hi"、max_tokens 5）。请求由组装根（app.Gateway.TestAccount）走和真实请求同一个插件、令牌、代理、TLS、连接发出去，
// 不走路由挑号。

// ErrCannotTest 是这个号现在不能测（停用了、设置不对、没有能用的模型）：接口回 400，原因写给人看。
var ErrCannotTest = errors.New("账号不可测试")

// TestRequest 是 POST /admin/api/accounts/{id}/test 的请求体（可以空）。model 空时用这个号清单里第一个能用的模型。
type TestRequest struct {
	Model string `json:"model"`
}

// TestResult 是测试连接的结果。通的例子：
// {"ok":true,"model":"claude-sonnet-4-5","status":200,"first_ms":820,"total_ms":1130,"reply":"Hi!","tokens":{…},"request_id":"…"}。
// 不通的例子：{"ok":false,"status":429,"error":"…","action":"这个号冷却到 14:20（约 30 分钟）",…}。
type TestResult struct {
	OK        bool        `json:"ok"`
	Model     string      `json:"model"`      // 发的模型名（客户端的写法，插件按模型映射换名）
	Status    int         `json:"status"`     // 上游的状态码；没发出去时 0 或网关给的状态码（例：502 连不上）
	FirstMS   *int64      `json:"first_ms"`   // 第一个字到的耗时（毫秒）；没收到内容时 null
	TotalMS   int64       `json:"total_ms"`   // 总耗时（毫秒）
	Reply     string      `json:"reply"`      // 回复的前 200 个字
	Tokens    *tokensBody `json:"tokens"`     // 上游回的用量；拿不到时 null（由 Usage 写出）
	Error     string      `json:"error"`      // 不通时的错误原文（不含令牌）
	Action    string      `json:"action"`     // 不通时这个错误会怎么处理这个号，例“冷却中 · 11-26 14:20 恢复，约 30 分钟”
	RequestID string      `json:"request_id"` // 请求记录里的请求编号
	// Usage 是组装根交回的用量（换成 Tokens 写出）。
	Usage *store.Tokens `json:"-"`
}

// testAccount 测一个号（只有管理员能测）。号不存在回 404；不能测回 400；上游不通照样回 200，ok 为假。
func (a *Admin) testAccount(w http.ResponseWriter, r *http.Request) {
	if a.d.Test == nil {
		writeError(w, http.StatusNotFound, "不支持测试连接")
		return
	}
	if !a.adminOnly(w, r) {
		return
	}
	var req TestRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, "请求体要写 JSON，例 {\"model\": \"claude-sonnet-4-5\"}")
		return
	}
	id := r.PathValue("id")
	res, err := a.d.Test(r.Context(), id, req.Model)
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "账号 "+id+" 不存在")
	case errors.Is(err, ErrCannotTest):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		a.d.Log.Warn("测试连接出错", "account", id, "err", err)
		writeError(w, http.StatusInternalServerError, err.Error())
	default:
		out := res
		if res.Usage != nil {
			tb := newTokensBody(*res.Usage)
			out.Tokens = &tb
		}
		a.d.Log.Info("测试连接", "account", id, "model", out.Model, "ok", out.OK, "status", out.Status, "user", currentUser(r))
		writeJSON(w, http.StatusOK, out)
	}
}
