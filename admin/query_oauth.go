package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"strings"

	"rosetta/store"
)

// 账号的阿里云 OAuth 查询凭据授权（百炼 Token Plan 查额度用，和推理 API Key 分开）：
//  1. start：生成 state 和 PKCE verifier，存 oauth_logins（10 分钟过期），回阿里云授权地址；
//  2. 管理员在浏览器里授权，跳到回调地址（本机 127.0.0.1 打不开是正常的），把整个地址贴回来；
//  3. finish：用 code + verifier 换 OAuth token，保存为查询凭据。

const (
	queryOAuthPlatform = "aliyun-query"
	// queryOAuthRedirect 是百炼 CLI 登记的 OAuth 回调地址（不改端口，免得阿里云 IAM 不认）。
	queryOAuthRedirect = "http://127.0.0.1:12345/oauth/callback"
)

// queryOAuthStart 开始一次阿里云 OAuth 查询凭据授权，回授权地址。
func (a *Admin) queryOAuthStart(w http.ResponseWriter, r *http.Request) {
	if a.d.QueryOAuthStart == nil {
		writeError(w, http.StatusNotFound, "不支持阿里云 OAuth 授权")
		return
	}
	id := r.PathValue("id")
	state, verifier := random(32), random(96)
	sum := sha256.Sum256([]byte(verifier))
	now := a.d.Now()
	u, err := a.d.QueryOAuthStart(r.Context(), id, state, base64.RawURLEncoding.EncodeToString(sum[:]), queryOAuthRedirect)
	if err != nil {
		if isStoreError(err) {
			a.storeError(w, "开始授权 "+id, err)
		} else {
			writeError(w, http.StatusBadRequest, "开始授权 "+id+" 失败："+err.Error())
		}
		return
	}
	p := store.OAuthLogin{State: state, Platform: queryOAuthPlatform, Account: id, Verifier: verifier, User: currentUser(r),
		CreatedAt: now, ExpiresAt: now.Add(loginTTL)}
	if err := a.d.Store.SaveOAuthLogin(r.Context(), p, now); err != nil {
		a.storeError(w, "保存授权状态", err)
		return
	}
	a.d.Log.Info("阿里云 OAuth 授权开始", "account", id)
	writeJSON(w, http.StatusOK, oauthStarted{URL: u, State: state, ExpiresAt: stamp(p.ExpiresAt)})
}

// queryOAuthFinish 完成一次阿里云 OAuth 查询凭据授权：回调地址里的 code + verifier 换 token 并保存。
func (a *Admin) queryOAuthFinish(w http.ResponseWriter, r *http.Request) {
	if a.d.QueryOAuthFinish == nil {
		writeError(w, http.StatusNotFound, "不支持阿里云 OAuth 授权")
		return
	}
	id := r.PathValue("id")
	var b oauthFinishBody
	if !readBody(w, r, &b, `{"callback"}`) {
		return
	}
	a.d.Log.Info("阿里云 OAuth 授权请求", "op", "finish", "account", id, "callback_len", len(b.Callback))
	q, err := parseCallback(b.Callback)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if e := q.Get("error"); e != "" {
		writeError(w, http.StatusBadRequest, "授权失败："+cmp.Or(q.Get("error_description"), e))
		return
	}
	code, state := q.Get("code"), q.Get("state")
	if c, s, ok := strings.Cut(code, "#"); ok {
		code = c
		if s != "" {
			if state != "" && state != s {
				writeError(w, http.StatusBadRequest, "回调 URL 的 code 和 state 不一致")
				return
			}
			state = s
		}
	}
	if code == "" || state == "" {
		writeError(w, http.StatusBadRequest, "回调 URL 缺少 code 或 state")
		return
	}
	p, forbidden, err := a.d.Store.TakeOAuthLogin(r.Context(), state, currentUser(r), a.d.Now())
	if err != nil {
		a.storeError(w, "读取授权状态", err)
		return
	}
	switch {
	case forbidden && p != nil:
		writeError(w, http.StatusForbidden, "本次授权由 "+p.User+" 发起，只能由其完成")
		return
	case p == nil:
		writeError(w, http.StatusGone, "授权已过期或已完成，请重新开始")
		return
	case p.Platform != queryOAuthPlatform || p.Account != id:
		// 提交到了别的账号的接口：把状态放回去，正确账号还能接着用。
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复阿里云 OAuth 授权状态失败", "account", id, "err", serr)
		}
		writeError(w, http.StatusBadRequest, "授权状态和账号不匹配，请重新开始")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	if err := a.d.QueryOAuthFinish(ctx, id, code, p.Verifier, queryOAuthRedirect); err != nil {
		if isStoreError(err) {
			a.storeError(w, "保存阿里云 OAuth 查询凭据", err)
			return
		}
		// 换 token 失败时把这次授权状态放回去，同一个回调 URL 可以重试。
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复阿里云 OAuth 授权状态失败", "account", id, "err", serr)
		}
		a.d.Log.Warn("阿里云 OAuth 授权失败", "account", id, "err", err)
		writeError(w, http.StatusBadRequest, "授权失败："+err.Error())
		return
	}
	a.d.Log.Info("阿里云 OAuth 授权完成", "account", id)
	writeJSON(w, http.StatusOK, oauthFinished{Account: id})
}

// queryOAuthClear 解除账号的阿里云 OAuth 查询凭据授权（只删本地保存的 token）。
func (a *Admin) queryOAuthClear(w http.ResponseWriter, r *http.Request) {
	if a.d.QueryOAuthClear == nil {
		writeError(w, http.StatusNotFound, "不支持阿里云 OAuth 授权")
		return
	}
	if err := a.d.QueryOAuthClear(r.Context(), r.PathValue("id")); err != nil {
		if isStoreError(err) {
			a.storeError(w, "解除阿里云 OAuth 授权", err)
		} else {
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
