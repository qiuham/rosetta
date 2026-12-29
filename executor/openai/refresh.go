package openai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// tokenReply 是刷新接口的回复（照 sub2api pkg/openai/oauth.go 第 224 行 TokenResponse）。
type tokenReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	IDToken      string `json:"id_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// exchange 见 cred.Exchange：POST {token_url}，表单 grant_type=refresh_token、client_id、refresh_token、scope。
// 回复缺新的 access_token 或 refresh_token 时算结果未知（needs_human）：旧的 refresh token 可能已经用掉。
func (e *Executor) exchange(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) (cred.Stored, cred.AuthReason, error) {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"client_id":     {e.api(acct).ClientID},
		"refresh_token": {c.RefreshToken},
		"scope":         {e.api(acct).RefreshScope},
	}
	body, reason, err := e.postToken(ctx, client, acct, form)
	if err != nil {
		return c, reason, err
	}
	var t tokenReply
	if err := json.Unmarshal(body, &t); err != nil || t.AccessToken == "" || t.RefreshToken == "" {
		return c, cred.AuthNeedsHuman, errors.New("刷新回复里缺 access_token 或 refresh_token（结果未知）")
	}
	next := c
	next.AccessToken, next.RefreshToken = t.AccessToken, t.RefreshToken
	if t.IDToken != "" {
		next.IDToken = t.IDToken
		if cl, ok := parseJWT(t.IDToken); ok && cl.Auth.AccountID != "" {
			next.AccountID = cl.Auth.AccountID
		}
		if until := subscriptionUntil(t.IDToken); !until.IsZero() {
			next.SubscriptionUntil = until // 续费后新的 id_token 带新的到期时刻
		}
	}
	next.ExpiresAt = time.Time{}
	if t.ExpiresIn > 0 {
		next.ExpiresAt = e.opt.Now().Add(time.Duration(t.ExpiresIn) * time.Second).UTC().Truncate(time.Second)
	}
	return next, "", nil
}

// postToken 发 POST {token_url}（刷新和登录换令牌共用）：表单 form，头 Content-Type、Accept 和身份里的 User-Agent、Originator
// （sub2api 换令牌、刷新都发这两个：openai_oauth_service.go 第 47 到 52 行）。结果见 cred.Reply。
func (e *Executor) postToken(ctx context.Context, client *http.Client, acct cred.Account, form url.Values) ([]byte, cred.AuthReason, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.api(acct).TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, cred.AuthNeedsHuman, err
	}
	for _, h := range e.api(acct).RefreshHeaders { // 凭据面不发 Version（sub2api openai_codex_identity.go 第 92 到 96 行）
		req.Header.Set(h.Name, cred.FillVersion(h.Value, e.version(acct)))
	}
	return cred.Reply(convert.SendHTTP(client, req))
}
