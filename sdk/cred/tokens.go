package cred

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"rosetta/sdk/convert"
)

// OAuth 号的令牌：执行器写“怎么用 refresh token 换新令牌”（Exchange）和过期时刻（TokenRules），
// 框架照它管读凭据、看状态、快过期时刷新、同一个号同时只刷一次、刷新租约、失败后拦住（rosetta/executor/oauth），交回 Tokens。
// 刷新的规矩（docs/host.md 第七节规矩 4）：refresh token 默认当作只能用一次；结果未知时不再自动刷，凭据的 state 写 needs_human。

// Tokens 管一个执行器全部 OAuth 号的令牌，框架实现。并发安全。错误是 *AuthError，或包着 ErrReusable 的错误（refresh token 还能再用）。
type Tokens interface {
	// Token 取能用的凭据：快过期时先刷新（刷新请求用 client 发）。
	Token(ctx context.Context, acct Account, client *http.Client) (Stored, error)
	// Usable 读凭据并检查状态和拦截，不发请求。执行器的 Check 用它。
	Usable(ctx context.Context, acct Account) (Stored, error)
	// Next 是下次刷新令牌的时刻（不发请求）；不会自动刷新时返回 false。
	Next(ctx context.Context, acct Account) (time.Time, bool)
	// Refresh 刷新令牌：force 为假时到时候了才刷（后台），为真时马上刷（手动）。
	Refresh(ctx context.Context, acct Account, client *http.Client, force bool) error
	// RefreshVersion 强制刷新：凭据里的令牌还是 version（VersionOf）那一版才刷，已经换过就返回 nil。
	RefreshVersion(ctx context.Context, acct Account, version uint64, client *http.Client) error
}

// TokenRules 是一家上游的令牌规矩，执行器交给框架的 NewTokens。
type TokenRules struct {
	Exchange  Exchange                    // 必须给
	ExpiresAt func(Stored) time.Time      // 令牌的过期时刻；nil 时用 Stored.ExpiresAt。零值表示不知道
	Skew      func(Account) time.Duration // 号离过期不到这么久就刷新（平台选项 refresh_skew）；必须给
	// Plan 在刷新成功、新令牌写进存储以后认号的订阅套餐：返回显示名（按号合并后的平台选项 plans 认），认不出返回空串。
	// 可以发官方客户端刷新后本来就发的请求（用 client；例 Claude Code 刷新后取一次 /api/oauth/profile）。框架把它记进库，
	// 和“查询额度”时认出的同一处。nil 时不认。
	Plan func(ctx context.Context, client *http.Client, acct Account, c Stored) string
}

// NewTokens 按规矩建一个 Tokens，框架给（凭据存储、时钟由框架定）。
type NewTokens func(TokenRules) Tokens

// Exchange 用号 acct 的凭据 c 里的 refresh token 换新令牌（地址、client_id 等取 acct 合并后的平台选项），
// 返回换完的凭据（State 由框架写）。只发请求、解析回复，不写存储。
// 请求用 client 发：这个号自己的客户端（见 Executor）。
// 失败时返回原因 relogin 或 needs_human；refresh token 还能再用时原因为空、错误包着 ErrReusable：
// 请求没发出去（Reply 已经这样分好：发请求那一步的错误包着 convert.ErrNotSent）；上游叫等到某个时刻再来（返回 *WaitError）；
// 这家的 refresh token 不轮换、结果未知也不会作废它（执行器自己认，例如 Google 的 5xx）。
type Exchange func(ctx context.Context, client *http.Client, acct Account, c Stored) (Stored, AuthReason, error)

// Fetcher 按 TLS 档案发一个请求（框架的核心实现，执行器刷新令牌时照官方客户端握手用）：请求头照给的顺序和大小写写，
// 回复体按 Content-Encoding 解码；在写出请求以前失败时，错误包着 convert.ErrNotSent。p 为 nil 时用 Go 标准库。
type Fetcher interface {
	Do(ctx context.Context, client *http.Client, p *convert.TLSProfile, method, url string, h convert.Header, body []byte) (*http.Response, error)
}

// ErrReusable（名字暂定）：refresh token 还能再用，下次还能拿它刷新。三种情况：
//   - 刷新请求根本没发出去，服务器没见过它（Post 认）；
//   - 上游回 429 叫等一会儿再来（*WaitError，只有执行器认了才算，例如 anthropic）；
//   - 这家的 refresh token 不轮换，结果未知也不会作废它（执行器认，例如 Google 的 5xx、超时）。
var ErrReusable = errors.New("refresh token 还能再用")

// WaitError 是稍后再刷：到 Until 以前同一个 refresh token 不再发刷新请求，旧令牌没过期就先用旧的；不写 state。
// 执行器可以直接返回它（例如回 429 带 Retry-After）；Exchange 返回别的 ErrReusable 时 Tokens 按 RetryLater 包成它。
// 错误包着 ErrReusable。
type WaitError struct {
	Until time.Time
	Err   error
}

func (e *WaitError) Error() string {
	return fmt.Sprintf("稍后再刷，%s 以前不刷：%v", e.Until.UTC().Format(time.RFC3339), e.Err)
}

func (e *WaitError) Unwrap() []error { return []error{ErrReusable, e.Err} }

// HTTPError 是刷新接口回的非 200（Reply 返回）。错误文字只带状态码和错误码，不带回复原文。
type HTTPError struct {
	Status int
	Header http.Header
	Code   string // ErrorCode 取的错误码，例如 "invalid_grant: refresh_token_reused"
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("刷新接口回 %d（%s）", e.Status, e.Code)
}

// permanentCodes 出现在刷新接口的错误回复里就说明 refresh token 已作废，只能重新登录。
// 照 CPA internal/auth/codex/openai_auth.go isNonRetryableRefreshErr；invalid_grant 是 RFC 6749 5.2 的标准错误码，
// Anthropic 的刷新接口也用它（sub2api oauth_refresh_api.go 第 411 到 414 行按它认，推断）。
// unauthorized_client、access_denied 也是 RFC 6749 5.2 的错误码，sub2api 对 Google 的刷新按它们认
// （antigravity_oauth_service.go 第 261 到 275 行 isNonRetryableAntigravityOAuthError）。
var permanentCodes = []string{
	"refresh_token_reused", "refresh_token_expired", "refresh_token_invalidated",
	"invalid_grant", "token_revoked", "invalid_client", "unauthorized_client", "access_denied",
}

// Reply 读刷新请求的结果（发请求那一步的返回值，例：Reply(client.Do(req))），回 200 时返回回复体。失败时返回原因：
//   - relogin：回 401，或回复里有 permanentCodes 里的词；
//   - needs_human：其余全部，包括发出后的网络错、超时、5xx、429、别的 4xx（执行器可以再分，见下）。
//     这些情况服务器可能已经作废了旧的 refresh token（结果未知），照 CPA 当作不能自动重试；
//   - 请求肯定没发出去：原因为空，错误包着 ErrReusable。调用方不写 state。
//
// 非 200 的错误是 *HTTPError，执行器能按状态码再分（例如 anthropic 把 429 改成 *WaitError）。
// 发出后的网络错、回复没读完包着 ErrUnknown，执行器能认出“结果未知”（例如 Google 改成稍后再刷）。
//
// 错误文字不含令牌：回复体只取 error、error_description 两个字段。
func Reply(resp *http.Response, err error) ([]byte, AuthReason, error) {
	if err != nil {
		if errors.Is(err, convert.ErrNotSent) {
			return nil, "", fmt.Errorf("%w（刷新请求没发出去）：%w", ErrReusable, err)
		}
		return nil, AuthNeedsHuman, fmt.Errorf("%w：刷新请求没拿到回复：%w", ErrUnknown, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, AuthNeedsHuman, fmt.Errorf("%w：刷新回复没读完：%w", ErrUnknown, err)
	}
	if resp.StatusCode != http.StatusOK {
		code := ErrorCode(body)
		reason := AuthNeedsHuman
		if resp.StatusCode == http.StatusUnauthorized || IsPermanent(code) {
			reason = AuthRelogin
		}
		return nil, reason, &HTTPError{Status: resp.StatusCode, Header: resp.Header, Code: code}
	}
	return body, "", nil
}

// ErrUnknown：刷新请求发出去了，但没拿到完整的回复（发出后超时、连接被重置、回复读一半断了）。服务器可能已经用掉了
// refresh token。Reply 返回的这类错误包着它，原因是 needs_human。
var ErrUnknown = errors.New("刷新结果未知")

// IsPermanent 报告刷新接口的错误码说明 refresh token 已作废（只能重新登录）。
func IsPermanent(code string) bool {
	low := strings.ToLower(code)
	for _, p := range permanentCodes {
		if strings.Contains(low, p) {
			return true
		}
	}
	return false
}

// ErrorCode 从刷新接口的错误回复里取错误码和说明，例如 "invalid_grant: refresh_token_reused"。
// error 可能是字符串，也可能是 {code, message, type} 对象。取不到时返回 "没有错误码"。
func ErrorCode(body []byte) string {
	var v struct {
		Error any    `json:"error"`
		Desc  string `json:"error_description"`
	}
	if json.Unmarshal(body, &v) != nil {
		return "没有错误码"
	}
	var parts []string
	switch x := v.Error.(type) {
	case string:
		parts = append(parts, x)
	case map[string]any:
		for _, k := range []string{"code", "type", "message"} {
			if s, ok := x[k].(string); ok && s != "" {
				parts = append(parts, s)
			}
		}
	}
	if v.Desc != "" {
		parts = append(parts, v.Desc)
	}
	if len(parts) == 0 {
		return "没有错误码"
	}
	s := strings.Join(parts, ": ")
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// VersionOf 是凭据的版本号（convert.Credential.Version）：access token 的 sha256 前 8 字节，换了令牌就变。
func VersionOf(accessToken string) uint64 {
	sum := sha256.Sum256([]byte(accessToken))
	return binary.BigEndian.Uint64(sum[:8])
}
