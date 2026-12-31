package admin

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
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
	quotaOAuthPlatform = "quota-oauth"
	// quotaOAuthRedirect 是百炼 CLI 登记的 OAuth 回调地址（不改端口，免得阿里云 IAM 不认）。
	quotaOAuthRedirect = "http://127.0.0.1:12345/oauth/callback"
)

// QuotaOAuthStartResult 是一次查询凭据 OAuth 授权的开始结果（组装根给）。
type QuotaOAuthStartResult struct {
	URL       string
	Flow      string // "" 或 redirect 是回调方式；device 是设备码方式
	UserCode  string
	Pending   string
	ExpiresAt time.Time
}

type quotaOAuthSettings struct {
	Flow    string `json:"flow,omitempty"`
	Pending string `json:"pending,omitempty"`
}

func encodeQuotaOAuthSettings(st quotaOAuthSettings) string {
	if st.Flow == "" {
		return ""
	}
	b, _ := json.Marshal(st)
	return string(b)
}

func decodeQuotaOAuthSettings(s string) quotaOAuthSettings {
	var st quotaOAuthSettings
	_ = json.Unmarshal([]byte(s), &st)
	return st
}

// restoreOAuthLogin 在请求失败时把消费掉的登录状态放回去（用独立的短超时，不让断连把状态弄丢）。
func (a *Admin) restoreOAuthLogin(ctx context.Context, p store.OAuthLogin) {
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := a.d.Store.SaveOAuthLogin(wctx, p, a.d.Now()); err != nil {
		a.d.Log.Warn("恢复 OAuth 授权状态失败", "account", p.Account, "err", err)
	}
}

// quotaOAuthStart 开始一次 OAuth 查询凭据授权，回授权地址（回调方式或设备码方式）。
func (a *Admin) quotaOAuthStart(w http.ResponseWriter, r *http.Request) {
	if a.d.QuotaOAuthStart == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	id := r.PathValue("id")
	state, verifier := random(32), random(96)
	sum := sha256.Sum256([]byte(verifier))
	now := a.d.Now()
	res, err := a.d.QuotaOAuthStart(r.Context(), id, state, base64.RawURLEncoding.EncodeToString(sum[:]), quotaOAuthRedirect)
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
	p := store.OAuthLogin{State: state, Platform: quotaOAuthPlatform, Account: id, Verifier: verifier, User: currentUser(r),
		Settings: encodeQuotaOAuthSettings(quotaOAuthSettings{Flow: res.Flow, Pending: res.Pending}), CreatedAt: now, ExpiresAt: expires}
	if err := a.d.Store.SaveOAuthLogin(r.Context(), p, now); err != nil {
		a.storeError(w, "保存授权状态", err)
		return
	}
	a.d.Log.Info("OAuth 查询授权开始", "account", id, "flow", res.Flow)
	writeJSON(w, http.StatusOK, oauthStarted{URL: res.URL, State: state, ExpiresAt: stamp(p.ExpiresAt), Flow: res.Flow, UserCode: res.UserCode})
}

// quotaOAuthFinish 完成一次 OAuth 查询凭据授权：回调地址里的 code + verifier 换 token，或设备码方式轮询一次。
func (a *Admin) quotaOAuthFinish(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var b oauthFinishBody
	if !readBody(w, r, &b, `{"callback", "state"}`) {
		return
	}
	if b.State != "" && b.Callback == "" {
		a.quotaOAuthDevicePoll(w, r, id, b.State)
		return
	}
	if a.d.QuotaOAuthFinish == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	a.d.Log.Info("OAuth 查询授权请求", "op", "finish", "account", id, "callback_len", len(b.Callback))
	if cb := strings.TrimSpace(b.Callback); strings.Contains(cb, "://") {
		u, uerr := url.Parse(cb)
		want, _ := url.Parse(quotaOAuthRedirect)
		if uerr != nil || u.Scheme != want.Scheme || u.Host != want.Host || u.Path != want.Path || u.User != nil {
			writeError(w, http.StatusBadRequest, "回调地址不对：只接受授权页跳到的回调地址")
			return
		}
	}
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
	case p.Platform != quotaOAuthPlatform || p.Account != id:
		// 提交到了别的账号的接口：把状态放回去，正确账号还能接着用。
		a.restoreOAuthLogin(r.Context(), *p)
		writeError(w, http.StatusBadRequest, "授权状态和账号不匹配，请重新开始")
		return
	case decodeQuotaOAuthSettings(p.Settings).Flow == "device":
		a.restoreOAuthLogin(r.Context(), *p)
		writeError(w, http.StatusBadRequest, "这次授权是设备码方式，请在网页上点完成授权")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	if err := a.d.QuotaOAuthFinish(ctx, id, code, p.Verifier, quotaOAuthRedirect); err != nil {
		// 换 token 或保存失败都把 state 放回去，别让重试只拿到 410。
		a.restoreOAuthLogin(r.Context(), *p)
		if isStoreError(err) {
			a.storeError(w, "保存 OAuth 查询凭据", err)
			return
		}
		a.d.Log.Warn("OAuth 授权失败", "account", id, "err", err)
		writeError(w, http.StatusBadRequest, "授权失败："+err.Error())
		return
	}
	a.d.Log.Info("OAuth 查询授权完成", "account", id)
	writeJSON(w, http.StatusOK, oauthFinished{Account: id})
}

// quotaOAuthDevicePoll 轮询一次设备码 OAuth 授权：还没确认时保留状态并回 pending；确认后保存查询凭据。
func (a *Admin) quotaOAuthDevicePoll(w http.ResponseWriter, r *http.Request, id, state string) {
	if a.d.QuotaOAuthDevicePoll == nil {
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
	case p.Platform != quotaOAuthPlatform || p.Account != id:
		writeError(w, http.StatusBadRequest, "授权状态和账号不匹配，请重新开始")
		return
	}
	st := decodeQuotaOAuthSettings(p.Settings)
	if st.Flow != "device" {
		writeError(w, http.StatusBadRequest, "这次授权是回调方式，请提交回调 URL")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	done, err := a.d.QuotaOAuthDevicePoll(ctx, id, st.Pending, p.Verifier)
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

// quotaOAuthClear 解除账号的 OAuth 查询凭据授权（只删本地保存的 token）。
func (a *Admin) quotaOAuthClear(w http.ResponseWriter, r *http.Request) {
	if a.d.QuotaOAuthClear == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	if err := a.d.QuotaOAuthClear(r.Context(), r.PathValue("id")); err != nil {
		if isStoreError(err) {
			a.storeError(w, "解除 OAuth 授权", err)
		} else {
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
