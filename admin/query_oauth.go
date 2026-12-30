package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"rosetta/sdk/llm"
	"rosetta/store"
)

// 账号的 OAuth 查询凭据授权（百炼用阿里云回调方式，MiniMax 用设备码方式；和推理 API Key 分开）：
//  1. start：生成 state 和 PKCE verifier，存 oauth_logins（10 分钟过期），回授权地址；
//     回调方式（阿里云）管理员在浏览器里授权后把回调地址贴回来，finish 用 code + verifier 换 token；
//     设备码方式（MiniMax）在授权页确认后，管理网页带 state 反复调 finish，每次轮询一次 token 端点。
//  2. 授权完成后把 OAuth refresh/access token 保存为查询凭据。

const (
	queryOAuthPlatform = "query-oauth"
	// queryOAuthRedirect 是百炼 CLI 登记的 OAuth 回调地址（不改端口，免得阿里云 IAM 不认）。
	queryOAuthRedirect = "http://127.0.0.1:12345/oauth/callback"
)

// QueryOAuthStartResult 是一次查询凭据 OAuth 授权的开始结果（组装根给）。
type QueryOAuthStartResult struct {
	URL       string
	Flow      string // "" 或 redirect 是回调方式；device 是设备码方式
	UserCode  string
	Pending   string
	ExpiresAt time.Time
}

type queryOAuthSettings struct {
	Flow    string `json:"flow,omitempty"`
	Pending string `json:"pending,omitempty"`
}

func encodeQueryOAuthSettings(st queryOAuthSettings) string {
	if st.Flow == "" {
		return ""
	}
	b, _ := json.Marshal(st)
	return string(b)
}

func decodeQueryOAuthSettings(s string) queryOAuthSettings {
	var st queryOAuthSettings
	_ = json.Unmarshal([]byte(s), &st)
	return st
}

// queryOAuthStart 开始一次 OAuth 查询凭据授权，回授权地址（回调方式或设备码方式）。
func (a *Admin) queryOAuthStart(w http.ResponseWriter, r *http.Request) {
	if a.d.QueryOAuthStart == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	id := r.PathValue("id")
	state, verifier := random(32), random(96)
	sum := sha256.Sum256([]byte(verifier))
	now := a.d.Now()
	res, err := a.d.QueryOAuthStart(r.Context(), id, state, base64.RawURLEncoding.EncodeToString(sum[:]), queryOAuthRedirect)
	if err != nil {
		if isStoreError(err) {
			a.storeError(w, "开始授权 "+id, err)
		} else {
			writeError(w, http.StatusBadRequest, "开始授权 "+id+" 失败："+err.Error())
		}
		return
	}
	expires := now.Add(loginTTL)
	if !res.ExpiresAt.IsZero() && res.ExpiresAt.Before(expires) {
		expires = res.ExpiresAt
	}
	p := store.OAuthLogin{State: state, Platform: queryOAuthPlatform, Account: id, Verifier: verifier, User: currentUser(r),
		Settings: encodeQueryOAuthSettings(queryOAuthSettings{Flow: res.Flow, Pending: res.Pending}), CreatedAt: now, ExpiresAt: expires}
	if err := a.d.Store.SaveOAuthLogin(r.Context(), p, now); err != nil {
		a.storeError(w, "保存授权状态", err)
		return
	}
	a.d.Log.Info("OAuth 查询授权开始", "account", id, "flow", res.Flow)
	writeJSON(w, http.StatusOK, oauthStarted{URL: res.URL, State: state, ExpiresAt: stamp(p.ExpiresAt), Flow: res.Flow, UserCode: res.UserCode})
}

// queryOAuthFinish 完成一次 OAuth 查询凭据授权：回调地址里的 code + verifier 换 token，或设备码方式轮询一次。
func (a *Admin) queryOAuthFinish(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var b oauthFinishBody
	if !readBody(w, r, &b, `{"callback", "state"}`) {
		return
	}
	if b.State != "" && b.Callback == "" {
		a.queryOAuthDevicePoll(w, r, id, b.State)
		return
	}
	if a.d.QueryOAuthFinish == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	a.d.Log.Info("OAuth 查询授权请求", "op", "finish", "account", id, "callback_len", len(b.Callback))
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
			a.d.Log.Warn("恢复 OAuth 授权状态失败", "account", id, "err", serr)
		}
		writeError(w, http.StatusBadRequest, "授权状态和账号不匹配，请重新开始")
		return
	case decodeQueryOAuthSettings(p.Settings).Flow == "device":
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复 OAuth 授权状态失败", "account", id, "err", serr)
		}
		writeError(w, http.StatusBadRequest, "这次授权是设备码方式，请在网页上点完成授权")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	if err := a.d.QueryOAuthFinish(ctx, id, code, p.Verifier, queryOAuthRedirect); err != nil {
		if isStoreError(err) {
			a.storeError(w, "保存 OAuth 查询凭据", err)
			return
		}
		// 换 token 失败时把这次授权状态放回去，同一个回调 URL 可以重试。
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复 OAuth 授权状态失败", "account", id, "err", serr)
		}
		a.d.Log.Warn("OAuth 授权失败", "account", id, "err", err)
		writeError(w, http.StatusBadRequest, "授权失败："+err.Error())
		return
	}
	a.d.Log.Info("OAuth 查询授权完成", "account", id)
	writeJSON(w, http.StatusOK, oauthFinished{Account: id})
}

// queryOAuthDevicePoll 轮询一次设备码 OAuth 授权：还没确认时保留状态并回 pending；确认后保存查询凭据。
func (a *Admin) queryOAuthDevicePoll(w http.ResponseWriter, r *http.Request, id, state string) {
	if a.d.QueryOAuthDevicePoll == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	p, forbidden, err := a.d.Store.PeekOAuthLogin(r.Context(), state, currentUser(r), a.d.Now())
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
		writeError(w, http.StatusBadRequest, "授权状态和账号不匹配，请重新开始")
		return
	}
	st := decodeQueryOAuthSettings(p.Settings)
	if st.Flow != "device" {
		writeError(w, http.StatusBadRequest, "这次授权是回调方式，请提交回调 URL")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	done, err := a.d.QueryOAuthDevicePoll(ctx, id, st.Pending, p.Verifier)
	cleanup := func() {
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer dcancel()
		if derr := a.d.Store.DeleteOAuthLogin(dctx, state); derr != nil {
			a.d.Log.Warn("删除 OAuth 授权状态失败", "account", id, "err", derr)
		}
	}
	if err != nil {
		terminal := errors.Is(err, llm.ErrQuotaOAuthDenied) || errors.Is(err, llm.ErrQuotaOAuthExpired)
		if terminal {
			cleanup()
		}
		if isStoreError(err) {
			a.storeError(w, "保存 OAuth 查询凭据", err)
			return
		}
		a.d.Log.Warn("OAuth 设备码授权失败", "account", id, "err", err)
		status := http.StatusBadRequest
		if errors.Is(err, llm.ErrQuotaOAuthExpired) {
			status = http.StatusGone
		}
		writeError(w, status, "授权失败："+err.Error())
		return
	}
	if !done {
		writeJSON(w, http.StatusOK, oauthFinished{Account: id, Pending: true})
		return
	}
	cleanup()
	a.d.Log.Info("OAuth 查询授权完成", "account", id)
	writeJSON(w, http.StatusOK, oauthFinished{Account: id})
}

// queryOAuthClear 解除账号的 OAuth 查询凭据授权（只删本地保存的 token）。
func (a *Admin) queryOAuthClear(w http.ResponseWriter, r *http.Request) {
	if a.d.QueryOAuthClear == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	if err := a.d.QueryOAuthClear(r.Context(), r.PathValue("id")); err != nil {
		if isStoreError(err) {
			a.storeError(w, "解除 OAuth 授权", err)
		} else {
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
