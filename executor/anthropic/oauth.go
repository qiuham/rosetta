package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// 刷新请求照 Claude Code 的样子（CPA internal/auth/claude/anthropic_auth.go 第 228 到 238 行 applyClaudeOAuthAxiosHeaders、
// 第 551 到 556 行请求体；sub2api repository/claude_oauth_service.go 第 230 到 262 行一样，只是没写 scope、axios 版本旧一些）。
// 头、scope、地址是平台选项（refresh_headers、refresh_scope、token_url，默认值在 conv/anthropic/official.yaml）。

// tokenReply 是刷新接口的回复里用到的字段（CPA anthropic_auth.go 第 136 到 150 行 tokenResponse）。
type tokenReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
	Account      struct {
		UUID string `json:"uuid"`
	} `json:"account"` // 号的账号编号（CPA tokenResponse.Account）：有就记下（identity.go）
}

// exchange 见 cred.Exchange：POST {TokenURL}，JSON 请求体 grant_type=refresh_token、refresh_token、client_id、scope。
//
// 回复没给新的 refresh_token 时沿用旧的：两家都这样做（CPA anthropic_auth.go 第 604 到 606 行；
// sub2api oauth_refresh_api.go 第 460 到 462 行只在有值时覆盖）。回复缺 access_token 时算结果未知（needs_human）。
// 刷新接口回 429：refresh token 没用掉，按 Retry-After 等一会儿再刷（返回 *cred.WaitError，不写 state）。
// 照 CPA anthropic_auth.go 第 582 到 588 行（429 时按 parseClaudeRetryAfter 拦住这个 refresh token，不算失败）；
// sub2api 不区分 429。用户 11-20 定照 CPA。
func (e *Executor) exchange(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) (cred.Stored, cred.AuthReason, error) {
	api := e.api(acct)
	reply, reason, err := e.postToken(ctx, client, acct, map[string]string{
		"grant_type":    "refresh_token",
		"refresh_token": c.RefreshToken,
		"client_id":     api.ClientID,
		"scope":         api.RefreshScope,
	})
	if he, ok := errors.AsType[*cred.HTTPError](err); ok && he.Status == http.StatusTooManyRequests {
		wait := retryAfter(he.Header, e.opt.Now(), seconds(api.RefreshWaitMin), seconds(api.RefreshWaitMax))
		return c, "", &cred.WaitError{Until: e.opt.Now().Add(wait), Err: err}
	}
	if err != nil {
		return c, reason, err
	}
	var t tokenReply
	if err := json.Unmarshal(reply, &t); err != nil || t.AccessToken == "" {
		return c, cred.AuthNeedsHuman, errors.New("刷新回复里缺 access_token（结果未知）")
	}
	next := c
	next.AccessToken = t.AccessToken
	if t.RefreshToken != "" {
		next.RefreshToken = t.RefreshToken
	}
	if t.Account.UUID != "" {
		next.AccountID = t.Account.UUID
	}
	next.ExpiresAt = time.Time{}
	if t.ExpiresIn > 0 {
		next.ExpiresAt = e.opt.Now().Add(time.Duration(t.ExpiresIn) * time.Second).UTC().Truncate(time.Second)
	}
	return next, "", nil
}

// postToken 发 POST {token_url}（刷新和登录换令牌共用）：JSON 请求体 body，头是选项 refresh_headers（照 Claude Code 的 axios）。
// 结果见 cred.Reply。body 是 map 时 encoding/json 按键名排序；要保留字段顺序就传结构体。
func (e *Executor) postToken(ctx context.Context, client *http.Client, acct cred.Account, body any) ([]byte, cred.AuthReason, error) {
	api := e.api(acct)
	b, err := json.Marshal(body)
	if err != nil {
		return nil, cred.AuthNeedsHuman, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, api.TokenURL, bytes.NewReader(b))
	if err != nil {
		return nil, cred.AuthNeedsHuman, err
	}
	for _, h := range api.RefreshHeaders {
		req.Header.Set(h.Name, cred.FillVersion(h.Value, e.version(acct)))
	}
	return cred.Reply(convert.SendHTTP(client, req))
}

// retryAfter 读 429 回复的等待时长：Retry-After（秒数或 HTTP 日期），再看 Retry-After-Ms；都没有时等 lo。
// 夹在 lo 到 hi 之间（选项 refresh_wait_min、refresh_wait_max，默认 5 秒到 5 分钟，CPA anthropic_auth.go 第 41、42 行）。
// 照 CPA anthropic_auth.go 第 92 到 120 行 clampClaudeRefreshBackoff、parseClaudeRetryAfter。
// 例子：Retry-After: 30 → 30 秒；Retry-After: 3600 → 5 分钟。
func retryAfter(h http.Header, now time.Time, lo, hi time.Duration) time.Duration {
	d := lo
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			d = time.Duration(n) * time.Second
		} else if t, err := http.ParseTime(v); err == nil {
			d = t.Sub(now)
		}
	} else if v := strings.TrimSpace(h.Get("Retry-After-Ms")); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			d = time.Duration(n) * time.Millisecond
		}
	}
	return min(max(d, lo), hi)
}
