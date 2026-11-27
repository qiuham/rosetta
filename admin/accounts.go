package admin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"rosetta/sdk/cred"

	"rosetta/store"
)

// accountModelsBody 是 GET /admin/api/accounts/{id}/models 的正文：这个号上次拉到的模型清单。
// 例：{"account":"cx01","fetched_at":"2026-11-20T10:05:31+08:00","error":"","models":[{"slug":"gpt-6.1-sol",…}]}。
type accountModelsBody struct {
	Account   string            `json:"account"`
	FetchedAt *string           `json:"fetched_at"` // 上次拉成功的时刻；没拉到过是 null
	Error     string            `json:"error"`      // 上次拉的错误；清单是上次拉成功的
	Models    []cred.ModelEntry `json:"models"`
}

// accountModels 回一个号的模型清单：只读 catalog 里已有的（catalog.Reports），不去上游拉。
// 号不存在回 404；号在但它的上游不同步清单、或还没拉过时，回空清单。
// 照 sub2api 的 GET /accounts/:id/models（internal/server/routes/admin.go:417）。
func (a *Admin) accountModels(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	accts, err := a.d.Store.Accounts(r.Context())
	if err != nil {
		a.storeError(w, "读取账号", err)
		return
	}
	if !slices.ContainsFunc(accts, func(x store.Account) bool { return x.ID == id }) {
		writeError(w, http.StatusNotFound, "账号 "+id+" 不存在")
		return
	}
	b := accountModelsBody{Account: id, Models: []cred.ModelEntry{}}
	for _, rep := range a.d.Catalog.Reports(true) {
		for _, ar := range rep.Accounts {
			if ar.Account == id {
				b.FetchedAt, b.Error = stampText(ar.FetchedAt), ar.Error
				b.Models = append(b.Models, ar.Models...)
			}
		}
	}
	writeJSON(w, http.StatusOK, b)
}

// batchBody 是 POST /admin/api/accounts/batch 的正文。action 是 enable、disable、delete、priority（改成 priority）、
// proxy（改成 proxy，空串是不走代理）、refresh（马上刷新令牌，refresh.go）。
type batchBody struct {
	IDs      []string `json:"ids"`
	Action   string   `json:"action"`
	Priority *int     `json:"priority"`
	Proxy    *string  `json:"proxy"`
}

// batchResult 是一个号的结果。ok 为假时 error 说原因，例“没有这一项”。
type batchResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// batchAction 是批量操作 b 对一个号做的事；action 写错、和值对不上时返回 nil 和原因。
func (a *Admin) batchAction(ctx context.Context, b batchBody) (func(id string) error, string) {
	now := a.d.Now()
	switch b.Action {
	case "enable":
		return func(id string) error { return store.EnableAccount(ctx, a.d.Store, id, now) }, ""
	case "disable":
		return func(id string) error { return a.d.Store.SetAccountEnabled(ctx, id, false, store.ReasonManualDisable) }, ""
	case "delete":
		return func(id string) error { return a.d.Store.DeleteAccount(ctx, id) }, ""
	case "priority", "proxy":
		if (b.Action == "priority") != (b.Priority != nil) || (b.Action == "proxy") != (b.Proxy != nil) {
			return nil, "action 是 priority 时只写 priority，是 proxy 时只写 proxy"
		}
		ch := store.AccountChange{Priority: b.Priority, Proxy: b.Proxy}
		return func(id string) error { return a.d.UpdateAccount(ctx, id, ch) }, "" // 和改一个号同一套检查（例：代理写法）
	case "refresh":
		return func(id string) error { return a.refreshBatch(ctx, id) }, ""
	}
	return nil, fmt.Sprintf("action 要写 enable、disable、delete、priority、proxy 或 refresh，不能写 %q", b.Action)
}

// batchAccounts 批量启用、停用、删号，一个号一个号地做，每个号的结果分开回（回 200）；
// 一个号失败（例如不存在）不影响别的号。照 sub2api 的 BatchDelete（internal/handler/admin/account_handler.go:1787）：
// 编号去重、空列表回 400、每个号单独记成败。启用、停用和 PATCH /accounts/{id} 用同一组函数。
func (a *Admin) batchAccounts(w http.ResponseWriter, r *http.Request) {
	var b batchBody
	if !readBody(w, r, &b, `{"ids", "action"}`) {
		return
	}
	do, msg := a.batchAction(r.Context(), b)
	if do == nil {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	ids := []string{}
	for _, id := range b.IDs {
		if id != "" && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		writeError(w, http.StatusBadRequest, "请至少选择一个账号")
		return
	}
	out := struct {
		Results []batchResult `json:"results"`
	}{Results: []batchResult{}}
	for _, id := range ids {
		res := batchResult{ID: id, OK: true}
		if err := do(id); err != nil {
			res.OK = false
			switch {
			case errors.Is(err, store.ErrNotFound):
				res.Error = "账号不存在"
			case !isStoreError(err) && (b.Action == "priority" || b.Action == "proxy" || b.Action == "refresh"):
				res.Error = err.Error() // 检查没过（说给人听）
			default:
				a.d.Log.Warn("批量改账号出错", "account", id, "action", b.Action, "err", err)
				res.Error = "数据库错误，详见日志"
			}
		}
		out.Results = append(out.Results, res)
	}
	writeJSON(w, http.StatusOK, out)
}
