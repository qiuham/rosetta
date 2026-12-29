package cred

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"rosetta/sdk/convert"
)

// Executor 是一家上游的凭据部分。业务包 auth 用它实现核心的 convert.Credentials。
//
// 带 client 的方法可能替这个号发请求（刷新令牌、取账号资料、开通项目），都用 client 发：它是这个号所在节点自己的客户端
// （core.Server.NodeClient，和这个号的对话请求同一个），所以不同的号不共用上游连接。
type Executor interface {
	// Credential 取账号能用的凭据（写成凭据槽的值），快过期时先刷新。不可用时返回 *AuthError。
	Credential(ctx context.Context, acct Account, client *http.Client) (convert.Credential, error)
	// RefreshVersion 强制刷新：凭据还是 version 那一版才刷，已经换过就返回 nil。
	RefreshVersion(ctx context.Context, acct Account, version uint64, client *http.Client) error
	// Check 不发请求，查这个账号的凭据现在能不能用：数据库里有、状态正常、没被拦住。
	// 网关拼快照时用它给“令牌不可用”冷却中的账号提前撤掉冷却（重新加号以后不用重启）。
	Check(acct Account) error
}

// Base 是号 acct 的地址：号上有（组装根算好的生效地址：号的、平台设置的或平台的默认地址）就用号的，没有用 def
// （执行器自己的默认地址），去掉末尾的 /。
func Base(acct Account, def string) string {
	if acct.BaseURL != "" {
		return strings.TrimRight(acct.BaseURL, "/")
	}
	return def
}

// AuthReason 是令牌不可用的原因。
type AuthReason string

// 令牌不可用的 3 种原因（设计稿 5.5 注意 1）。
const (
	AuthRelogin    AuthReason = "relogin"     // 刷新回 refresh_token_reused、invalid_grant 等：只能重新登录
	AuthNeedsHuman AuthReason = "needs_human" // 刷新结果未知（超时、网络错）：旧 refresh token 可能已作废，不再自动刷
	AuthMissing    AuthReason = "missing"     // 数据库里没有这个号的凭据，或数据库读不了：不用重新登录
)

// AuthError 是令牌不可用。pipeline 把它当一次失败交给 error 阶段，kind 是 auth。
// 错误文字不含令牌。
type AuthError struct {
	Account string
	Reason  AuthReason
	Err     error
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("账号 %s %s：%v", e.Account, reasonText[e.Reason], e.Err)
}

var reasonText = map[AuthReason]string{
	AuthRelogin:    "的令牌已作废，要重新登录",
	AuthNeedsHuman: "的令牌刷新结果未知，要人工看",
	AuthMissing:    "的凭据读不了",
}

func (e *AuthError) Unwrap() error { return e.Err }

// IsAuth 判断 err 是不是 *AuthError，是就返回它。
func IsAuth(err error) (*AuthError, bool) {
	var a *AuthError
	ok := errors.As(err, &a)
	return a, ok
}
