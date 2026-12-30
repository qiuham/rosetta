package admin

import (
	"context"
	"errors"
	"net/http"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/store"
)

// 加号对话框和账号页用的接口（11-26 设计稿第一、二节）：当场查、重新拉一个号的清单（批量导入在 importer.go）。

// Problem 是检查出的一项问题。Field 是哪一项，名字同 POST /api/accounts 的字段（id、platform、base_url、format、proxy、
// headers、options）；Message 说给人听。
type Problem struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

// checkBody 是 POST /api/accounts/check 的正文。写了 platform 是查要新加的号（名字查重、写法，和加号同一套检查）；
// 没写 platform 是查对已有的号 id 的改动（和 PATCH 同一套检查）。都不写库。
// 例：{"id":"ds01","platform":"deepseek","auth":"apikey","format":"claude","base_url":"https://api.deepseek.com/anthropic","proxy":"socks5://127.0.0.1:1080"}。
type checkBody struct {
	ID       string       `json:"id"`
	Platform string       `json:"platform"`
	Auth     account.Auth `json:"auth"` // 新号的认证方式：oauth（默认）或 apikey
	accountSettingsBody
}

// checkResult 是检查的结果：没有问题时 ok 为真。
type checkResult struct {
	OK       bool      `json:"ok"`
	Problems []Problem `json:"problems"`
}

// check 是 POST /api/accounts/check：当场查名字、代理写法、地址、格式、请求头、号的设置。总回 200（问题在正文里）；
// 查已有的号时号不在回 404。
func (a *Admin) check(w http.ResponseWriter, r *http.Request) {
	var b checkBody
	if !readBody(w, r, &b, `{"id", "platform", "auth", "proxy", …}`) {
		return
	}
	var ps []Problem
	var err error
	if b.Platform != "" {
		x := store.Account{ID: b.ID, Platform: b.Platform, Auth: b.Auth}
		b.apply(&x)
		var c store.Credential
		if b.QueryAccessKeyID != nil {
			c.QueryAccessKeyID = *b.QueryAccessKeyID
		}
		if b.QuerySecretAccessKey != nil {
			c.QuerySecretAccessKey = *b.QuerySecretAccessKey
		}
		ps, err = a.d.CheckNew(r.Context(), x, c, b.Preset != nil)
	} else {
		ps, err = a.d.CheckChange(r.Context(), b.ID, b.change())
	}
	if err != nil {
		if isStoreError(err) {
			a.storeError(w, "检查账号 "+b.ID, err)
		} else {
			writeError(w, http.StatusBadRequest, "检查账号 "+b.ID+" 失败："+err.Error())
		}
		return
	}
	res := checkResult{Problems: append([]Problem{}, ps...)}
	res.OK = len(res.Problems) == 0
	writeJSON(w, http.StatusOK, res)
}

// saveCredential 存一份新拿到的凭据（网页登录加新号）：oauth 凭据先按身份找同一个平台里已有的号（sameAccount），
// 找到就换它的令牌（Deps.Relogin，回 200 和那个号的名字）；找不到就用名字 id 加新号（Deps.AddAccount，回 201）。
func (a *Admin) saveCredential(ctx context.Context, platform, id string, auth account.Auth, settings accountSettingsBody, c store.Credential) (string, int, error) {
	if auth != account.AuthAPIKey {
		accts, err := a.d.Store.Accounts(ctx)
		if err != nil {
			return "", 0, err
		}
		for _, x := range accts {
			if x.Platform != platform || x.Auth == account.AuthAPIKey {
				continue
			}
			if cur, err := a.d.Store.Credential(ctx, x.ID); err == nil && sameAccount(cur, c) {
				return x.ID, http.StatusOK, a.d.Relogin(ctx, x.ID, c)
			}
		}
	}
	if id == "" {
		return "", 0, errors.New("请输入名称")
	}
	x := store.Account{ID: id, Platform: platform, Auth: auth}
	settings.apply(&x)
	return id, http.StatusCreated, a.d.AddAccount(ctx, x, c, settings.Preset != nil)
}

// syncAccount 是 POST /api/accounts/{id}/sync：马上给这一个号拉一次模型清单（账号页“重新拉清单”、加号后自动拉），
// 回同 GET /accounts/{id}/models 的正文。号不在用（没有、停用着、平台不能拉清单）回 404。
func (a *Admin) syncAccount(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	ar, err := a.d.SyncAccount(r.Context(), id)
	if err != nil { // 只有一种错：catalog.ErrUnknownAccount
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	b := accountModelsBody{Account: id, FetchedAt: stampText(ar.FetchedAt), Error: ar.Error, Models: ar.Models}
	if b.Models == nil {
		b.Models = []cred.ModelEntry{}
	}
	writeJSON(w, http.StatusOK, b)
}

// MapSuggestion 是推荐的模型名映射（Deps.SuggestMap 给）：Source 是按什么算的——models（按号拉到的模型清单，
// catalog.Suggest）、default（号还没拉到清单，用平台声明的起点表 reg.Platform.StartMap）、none（平台没有起点表）；
// Models 是清单里几个模型（不是 models 时为 0）。
type MapSuggestion struct {
	Source string
	Models int
	Map    map[string]string
}

// suggestedMap 是 GET /api/suggested-map?platform=&account= 的正文。
// 例：{"platform":"google","account":"ag01","source":"models","models":23,"map":{"claude-opus-5-5":"claude-opus-5-5-high"}}。
type suggestedMap struct {
	Platform string            `json:"platform"`
	Account  string            `json:"account"`
	Source   string            `json:"source"`
	Models   int               `json:"models"`
	Map      map[string]string `json:"map"`
}

// suggestMap 是 GET /api/suggested-map：加号时推荐的模型名映射（客户端发的名字 → 发给上游的名字），只给建议、不写设置。
// 写了 account 且这个号拉到了清单就按清单算，否则用平台的起点表。错误：400 没写 platform、号不是这个平台的；404 没有这个平台或号。
func (a *Admin) suggestMap(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	platform, id := q.Get("platform"), q.Get("account")
	if platform == "" {
		writeError(w, http.StatusBadRequest, "请填写 platform")
		return
	}
	if a.d.SuggestMap == nil {
		writeError(w, http.StatusNotFound, "暂无推荐映射")
		return
	}
	s, err := a.d.SuggestMap(r.Context(), platform, id)
	if err != nil {
		if isStoreError(err) {
			a.storeError(w, "", err)
		} else {
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	if s.Map == nil {
		s.Map = map[string]string{}
	}
	writeJSON(w, http.StatusOK, suggestedMap{Platform: platform, Account: id, Source: s.Source, Models: s.Models, Map: s.Map})
}
