package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"
)

// tokenReply 是 Google 刷新接口的回复里用到的键。样本的回复有 access_token、expires_in、scope、token_type、id_token，
// 没有 refresh_token。
type tokenReply struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// refreshHeader 是刷新请求的头：选项 refresh_headers，按先后写；Host、Content-Length 的值由核心的传输写。
// 默认值照样本（Host、User-Agent、Content-Length、Content-Type、Accept-Encoding；推断：agy 用 Go 的 net/http 发，
// 这是它走 HTTP/1.1 时的默认头），见 conv/antigravity/official.yaml。
func (e *Executor) refreshHeader(acct cred.Account) convert.Header {
	hs := e.api(acct).RefreshHeaders
	out := make(convert.Header, 0, len(hs))
	for _, h := range hs {
		if convert.IsTransportHeader(h.Name) {
			out = append(out, convert.Field{Name: h.Name, Slot: convert.SlotTransport})
			continue
		}
		out = append(out, convert.Field{Name: h.Name, Value: cred.FillVersion(h.Value, e.version(acct))})
	}
	return out
}

// lifetime 是回复里没有 expires_in 时 access token 的寿命：选项 token_life（Google 的 access token 一般 1 小时，推断，没核实）。
func (e *Executor) lifetime(acct cred.Account, expiresIn int64) time.Duration {
	if expiresIn > 0 {
		return time.Duration(expiresIn) * time.Second
	}
	return seconds(e.api(acct).TokenLife)
}

// exchange 见 cred.Exchange：照官方 agy 1.5.16 的刷新请求发（样本 testdata/private/official/agy/1.5.16/refresh/expired/
// side/001-token.*；第四关 official_test.go）：POST {token_url}，HTTP/1.1；头是 refreshHeader；
// 表单 client_id、client_secret、grant_type=refresh_token、refresh_token，按这个顺序（url.Values.Encode 按名字排，同样本），不传 scope。
// 连接照选项 tls 的档案建（Options.TLS，和主请求同一份：样本里这条连接的 ClientHello 和连 cloudcode-pa 的一样）。
// 代理、拨号、根证书取自 client（这个号自己的客户端）；Fetcher 按 client 分连接池，所以不同的号不共用刷新的连接。
//
// Google 的 refresh token 不轮换（推断，依据见 reusable），所以只有明确的拒绝才写 state：
//   - 回 401，或错误码是 invalid_grant 等（cred.Reply 分好）：relogin；
//   - 别的 4xx（429 除外）：needs_human，要人工看；
//   - 结果未知（发出后超时、读回复中断）、5xx、429、200 但缺 access_token：不写 state，稍后再刷（cred.RetryLater）。
//
// 用户 11-25 定（cpa-compare 报告“要你定的事”第 2 件）。以前照 Codex 的严格做法写 needs_human。
// 回复里没有新的 refresh token 时继续用旧的：两家都这样做（sub2api antigravity_oauth_service.go 第 464 到 466 行，
// CPA antigravity_executor_auth.go 第 138 到 140 行），Google 的刷新回复本来就不带它。
func (e *Executor) exchange(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) (cred.Stored, cred.AuthReason, error) {
	api := e.api(acct)
	form := url.Values{
		"client_id":     {api.ClientID},
		"client_secret": {api.ClientSecret},
		"grant_type":    {"refresh_token"},
		"refresh_token": {c.RefreshToken},
	}
	body, reason, err := e.postToken(ctx, client, acct, form)
	if err != nil {
		if reason != cred.AuthRelogin && reusable(err) {
			return c, "", fmt.Errorf("%w（Google 的 refresh token 不轮换）：%w", cred.ErrReusable, err)
		}
		return c, reason, err
	}
	var t tokenReply
	if err := json.Unmarshal(body, &t); err != nil || t.AccessToken == "" {
		return c, "", fmt.Errorf("%w（Google 的 refresh token 不轮换）：刷新回复里缺 access_token", cred.ErrReusable)
	}
	next := c
	next.AccessToken = t.AccessToken
	if t.RefreshToken != "" {
		next.RefreshToken = t.RefreshToken
	}
	next.ExpiresAt = e.opt.Now().Add(e.lifetime(acct, t.ExpiresIn)).UTC().Truncate(time.Second)
	return next, "", nil
}

// postToken 发 POST {token_url}（刷新和登录换令牌共用）：头 refreshHeader，表单 form，连接照选项 tls 的档案建（见 exchange）。
// 结果见 cred.Reply。
func (e *Executor) postToken(ctx context.Context, client *http.Client, acct cred.Account, form url.Values) ([]byte, cred.AuthReason, error) {
	o := e.opt.Settings(acct)
	return cred.Reply(e.opt.Fetch.Do(ctx, client, o.TLS, http.MethodPost, o.API().TokenURL, e.refreshHeader(acct), []byte(form.Encode())))
}

// reusable 报告这次刷新失败以后 refresh token 还能再用：结果未知、5xx、429。
//
// 依据（推断，没连刷两次核实）：
//  1. 官方 agy 1.5.16 刷新的样本（testdata/private/official/agy/1.5.16/refresh/expired/side/001-token.resp.body）
//     回复只有 access_token、expires_in、id_token、scope、token_type，没有新的 refresh_token；
//     agy 写回令牌文件时 refresh_token 原样不变（capture-agy-refresh-report.md 第 53 行）。不发新的，旧的就得一直能用。
//  2. sub2api 刷新失败后拿同一个 refresh token 最多再试 3 次（antigravity_oauth_service.go 第 173 到 210 行），
//     只有 invalid_grant 等 4 个错误码不再试（第 261 到 275 行）。
//  3. Google 的 OAuth 文档说 refresh token 一直有效，直到用户撤销、半年没用或超过数量上限（plan-antigravity.md 4.2）。
func reusable(err error) bool {
	if errors.Is(err, cred.ErrUnknown) {
		return true
	}
	he, ok := errors.AsType[*cred.HTTPError](err)
	return ok && (he.Status >= 500 || he.Status == http.StatusTooManyRequests)
}
