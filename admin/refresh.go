package admin

import (
	"context"
	"errors"
	"net/http"
)

// 手动刷新令牌（v2-refresh）。照 sub2api 的 POST /accounts/:id/refresh 和 POST /accounts/batch-refresh
// （internal/server/routes/admin.go 第 400、428 行）、CPA 的 POST /auth-files/refresh（internal/api/server_management.go
// 第 188 行，name 或 all）。批量走已有的 POST /admin/api/accounts/batch，action 写 refresh。

// ErrCannotRefresh 是这个号不能刷新令牌（被上游停用了、不是登录的号）：接口回 400。暂停的号能刷新。
var ErrCannotRefresh = errors.New("账号不支持刷新令牌")

// refreshBody 是 POST /admin/api/accounts/{id}/refresh 的正文。刷新失败不算接口失败（回 200），error 是原因。
// 例：{"ok":false,"error":"授权已撤销"}。号卡片的新状态再读 GET /admin/api/accounts。
type refreshBody struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// refreshAccount 马上刷新一个号的令牌，等刷完再回。
func (a *Admin) refreshAccount(w http.ResponseWriter, r *http.Request) {
	if a.d.Refresh == nil {
		writeError(w, http.StatusNotFound, "不支持刷新令牌")
		return
	}
	why, err := a.refreshOne(r.Context(), r.PathValue("id"))
	switch {
	case errors.Is(err, ErrCannotRefresh):
		writeError(w, http.StatusBadRequest, err.Error())
	case err != nil:
		a.storeError(w, "读取账号", err)
	default:
		writeJSON(w, http.StatusOK, refreshBody{OK: why == "", Error: why})
	}
}

// refreshOne 刷新号 id 的令牌。刷新失败时 why 是原因（例“授权已撤销”），err 为 nil；
// 号不存在（包着 store.ErrNotFound）、不能刷新（包着 ErrCannotRefresh）、读不了数据库时返回 err。
func (a *Admin) refreshOne(ctx context.Context, id string) (why string, err error) {
	if a.d.Refresh == nil {
		return "", ErrCannotRefresh
	}
	if _, err := a.d.Store.Credential(ctx, id); err != nil {
		return "", err
	}
	if err := a.d.Refresh(ctx, id); err != nil {
		if errors.Is(err, ErrCannotRefresh) {
			return "", err
		}
		return err.Error(), nil
	}
	return "", nil
}

// refreshBatch 是批量 refresh 对一个号做的事：刷新失败、不能刷新时返回给人看的错误（批量结果的 error）。
func (a *Admin) refreshBatch(ctx context.Context, id string) error {
	why, err := a.refreshOne(ctx, id)
	switch {
	case errors.Is(err, ErrCannotRefresh):
		return errors.New("账号被上游停用，或不是 OAuth 账号")
	case err != nil:
		return err
	case why != "":
		return errors.New(why)
	}
	return nil
}
