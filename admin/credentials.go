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

	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/store"
)

// OAuth 凭据槽位的授权（平台登录、百炼阿里云回调、MiniMax 设备码）：
//  1. start：生成 state 和 PKCE verifier，存 oauth_logins（10 分钟过期），回授权地址；
//     回调方式管理员在浏览器里授权后把回调地址贴回来，finish 用 code + verifier 换 token；
//     设备码方式在授权页确认后，管理网页带 state 反复调 finish，每次轮询一次 token 端点。
//  2. 授权完成后把 token 保存进账号的这个凭据槽位。

const (
	credentialOAuthPlatform = "credential"
	// credentialOAuthRedirect 是百炼 CLI 登记的 OAuth 回调地址（不改端口，免得阿里云 IAM 不认）。
	credentialOAuthRedirect = "http://127.0.0.1:12345/oauth/callback"
)

// CredentialAuthorizeStartResult 是一次 OAuth 凭据槽位授权的开始结果（组装根给）。
type CredentialAuthorizeStartResult struct {
	URL       string
	Flow      string // login 是平台登录；redirect 是回调方式；device 是设备码方式
	UserCode  string
	Pending   string
	ExpiresAt time.Time
}

// CredentialAuthorizeFinishResult 是完成一次槽位授权后回给网页的号信息（平台登录会换到邮箱/套餐）。
type CredentialAuthorizeFinishResult struct {
	Email string
	Plan  string
}

// CredentialDoc 是账号列表里一份凭据槽位的静态声明加运行时状态（不含任何令牌）。
type CredentialDoc struct {
	Slot           string   `json:"slot"`
	Title          string   `json:"title"`
	Kind           string   `json:"kind"`
	Flow           string   `json:"flow,omitempty"`
	Required       bool     `json:"required"`
	Capabilities   []string `json:"capabilities"`
	DefaultWindows []int    `json:"default_windows,omitempty"`
	Purpose        string   `json:"purpose,omitempty"`
	Configured     bool     `json:"configured"`
	State          string   `json:"state,omitempty"`
	Ready          bool     `json:"ready"`
	Missing        string   `json:"missing,omitempty"`
	ExpiresAt      *string  `json:"expires_at"`
	RefreshedAt    *string  `json:"refreshed_at"`
	RefreshError   string   `json:"refresh_error,omitempty"`
	CanAuthorize   bool     `json:"can_authorize,omitempty"`
	CanRemove      bool     `json:"can_remove,omitempty"`
}

// AccountCredentialView 是账号的凭据展示和能力汇总。
type AccountCredentialView struct {
	Credentials     []CredentialDoc
	UsageCapability string // quota / balance / unsupported
	UsageHint       string
}

type credentialOAuthSettings struct {
	Flow    string `json:"flow,omitempty"`
	Pending string `json:"pending,omitempty"`
}

func encodeCredentialOAuthSettings(st credentialOAuthSettings) string {
	if st.Flow == "" {
		return ""
	}
	b, _ := json.Marshal(st)
	return string(b)
}

func decodeCredentialOAuthSettings(s string) credentialOAuthSettings {
	var st credentialOAuthSettings
	_ = json.Unmarshal([]byte(s), &st)
	return st
}

// credentialAuthorize 开始一次槽位授权，回授权地址（平台登录、回调或设备码方式）。
func (a *Admin) credentialAuthorize(w http.ResponseWriter, r *http.Request) {
	if a.d.CredentialAuthorizeStart == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	id, slot := r.PathValue("id"), r.PathValue("slot")
	state, verifier := random(32), random(96)
	sum := sha256.Sum256([]byte(verifier))
	now := a.d.Now()
	res, err := a.d.CredentialAuthorizeStart(r.Context(), id, slot, state, base64.RawURLEncoding.EncodeToString(sum[:]), credentialOAuthRedirect)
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
	p := store.OAuthLogin{State: state, Platform: credentialOAuthPlatform, Slot: slot, Account: id, Verifier: verifier, User: currentUser(r),
		Settings: encodeCredentialOAuthSettings(credentialOAuthSettings{Flow: res.Flow, Pending: res.Pending}), CreatedAt: now, ExpiresAt: expires}
	if err := a.d.Store.SaveOAuthLogin(r.Context(), p, now); err != nil {
		a.storeError(w, "保存授权状态", err)
		return
	}
	a.d.Log.Info("凭据授权开始", "account", id, "slot", slot, "flow", res.Flow)
	writeJSON(w, http.StatusOK, oauthStarted{URL: res.URL, State: state, ExpiresAt: stamp(p.ExpiresAt), Flow: res.Flow, UserCode: res.UserCode})
}

// credentialAuthorizeFinish 完成一次槽位授权：回调地址里的 code + verifier 换 token，或设备码方式轮询一次。
func (a *Admin) credentialAuthorizeFinish(w http.ResponseWriter, r *http.Request) {
	id, slot := r.PathValue("id"), r.PathValue("slot")
	var b oauthFinishBody
	if !readBody(w, r, &b, `{"callback", "state"}`) {
		return
	}
	if b.State != "" && b.Callback == "" {
		a.credentialAuthorizePoll(w, r, id, slot, b.State)
		return
	}
	if a.d.CredentialAuthorizeFinish == nil {
		writeError(w, http.StatusNotFound, "不支持 OAuth 授权")
		return
	}
	a.d.Log.Info("凭据授权请求", "op", "finish", "account", id, "slot", slot, "callback_len", len(b.Callback))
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
	// 查询 OAuth 槽位固定用登记的本地回调地址；平台登录槽位用执行器自己的回调地址，不限制主机和路径。
	if cb := strings.TrimSpace(b.Callback); strings.Contains(cb, "://") {
		if pending, forbidden, perr := a.d.Store.PeekOAuthLogin(r.Context(), state, currentUser(r), a.d.Now()); perr == nil && !forbidden && pending != nil &&
			pending.Platform == credentialOAuthPlatform && pending.Account == id && pending.Slot == slot &&
			decodeCredentialOAuthSettings(pending.Settings).Flow != "login" {
			u, uerr := url.Parse(cb)
			want, _ := url.Parse(credentialOAuthRedirect)
			if uerr != nil || u.Scheme != want.Scheme || u.Host != want.Host || u.Path != want.Path || u.User != nil {
				writeError(w, http.StatusBadRequest, "回调地址不对：只接受授权页跳到的回调地址")
				return
			}
		}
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
	case p.Platform != credentialOAuthPlatform || p.Account != id || p.Slot != slot:
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复凭据授权状态失败", "account", id, "err", serr)
		}
		writeError(w, http.StatusBadRequest, "授权状态和账号或槽位不匹配，请重新开始")
		return
	case decodeCredentialOAuthSettings(p.Settings).Flow == "device":
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复凭据授权状态失败", "account", id, "err", serr)
		}
		writeError(w, http.StatusBadRequest, "这次授权是设备码方式，请在网页上点完成授权")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	res, err := a.d.CredentialAuthorizeFinish(ctx, id, slot, code, p.Verifier, p.State, credentialOAuthRedirect)
	if err != nil {
		// 登进去的是别的号：授权码已经用掉，不再放回 state。
		if errors.Is(err, cred.ErrOtherAccount) {
			a.d.Log.Warn("凭据授权登错了号", "account", id, "slot", slot, "err", err)
			writeError(w, http.StatusConflict, "账号 "+id+" 保存失败："+err.Error())
			return
		}
		// 换 token 或保存失败都把 state 放回去，别让用户重试时只拿到 410（存储错误也可能是一时的）。
		if serr := a.d.Store.SaveOAuthLogin(r.Context(), *p, a.d.Now()); serr != nil {
			a.d.Log.Warn("恢复凭据授权状态失败", "account", id, "err", serr)
		}
		if isStoreError(err) {
			a.storeError(w, "保存凭据", err)
			return
		}
		a.d.Log.Warn("凭据授权失败", "account", id, "slot", slot, "err", err)
		status := http.StatusBadRequest
		if decodeCredentialOAuthSettings(p.Settings).Flow == "login" {
			status = http.StatusBadGateway
			var he *cred.HTTPError
			if errors.As(err, &he) {
				status = http.StatusBadRequest
			}
		}
		writeError(w, status, "授权失败："+err.Error())
		return
	}
	a.d.Log.Info("凭据授权完成", "account", id, "slot", slot)
	writeJSON(w, http.StatusOK, oauthFinished{Account: id, Email: res.Email, Plan: res.Plan})
}

// credentialAuthorizePoll 轮询一次设备码授权：还没确认时保留状态并回 pending；确认后保存凭据。
func (a *Admin) credentialAuthorizePoll(w http.ResponseWriter, r *http.Request, id, slot, state string) {
	if a.d.CredentialAuthorizePoll == nil {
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
	case p.Platform != credentialOAuthPlatform || p.Account != id || p.Slot != slot:
		writeError(w, http.StatusBadRequest, "授权状态和账号或槽位不匹配，请重新开始")
		return
	}
	st := decodeCredentialOAuthSettings(p.Settings)
	if st.Flow != "device" {
		writeError(w, http.StatusBadRequest, "这次授权是回调方式，请提交回调 URL")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), loginTimeout)
	defer cancel()
	done, err := a.d.CredentialAuthorizePoll(ctx, id, slot, st.Pending, p.Verifier)
	cleanup := func() {
		dctx, dcancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		defer dcancel()
		if derr := a.d.Store.DeleteOAuthLogin(dctx, state); derr != nil {
			a.d.Log.Warn("删除凭据授权状态失败", "account", id, "slot", slot, "err", derr)
		}
	}
	if err != nil {
		terminal := errors.Is(err, llm.ErrQuotaOAuthDenied) || errors.Is(err, llm.ErrQuotaOAuthExpired)
		if terminal {
			cleanup()
		}
		if isStoreError(err) {
			a.storeError(w, "保存凭据", err)
			return
		}
		a.d.Log.Warn("凭据设备码授权失败", "account", id, "slot", slot, "err", err)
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
	a.d.Log.Info("凭据授权完成", "account", id, "slot", slot)
	writeJSON(w, http.StatusOK, oauthFinished{Account: id})
}

// credentialDelete 解除账号的一份非必需槽位授权（删掉这个槽位的 token 和它来源的数据）。
func (a *Admin) credentialDelete(w http.ResponseWriter, r *http.Request) {
	if a.d.CredentialDelete == nil {
		writeError(w, http.StatusNotFound, "不支持解除凭据授权")
		return
	}
	if err := a.d.CredentialDelete(r.Context(), r.PathValue("id"), r.PathValue("slot")); err != nil {
		if isStoreError(err) {
			a.storeError(w, "解除凭据授权", err)
		} else {
			writeError(w, http.StatusBadRequest, err.Error())
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
