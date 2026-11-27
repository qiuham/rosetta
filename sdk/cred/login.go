package cred

import (
	"context"
	"net/http"
)

// Login（名字暂定）是能在管理网页上登录加号的执行器：OAuth 授权码流程。管理接口 /admin/api/oauth/start、finish 用它。
//
// 流程：管理接口生成 state 和 PKCE 的 verifier → AuthURL 给授权地址 → 管理员在浏览器里登录，跳到打不开的 localhost
// 回调地址 → 把回调地址贴回来 → Redeem 用授权码换令牌、取号的身份 → 管理接口存成号。
// 授权地址、client_id、scope、回调地址、换令牌的请求照 CPA（各执行器的 login.go 写出处）。
type Login interface {
	// AuthURL 返回授权地址。state 是防伪的随机串；challenge 是 PKCE 的 S256 挑战，不用 PKCE 的上游不写进地址。
	AuthURL(state, challenge string) string
	// Redeem 用授权码 code 换令牌，再取号的身份（邮箱、账号编号、组织、项目）；身份取不到不报错，留空。
	// verifier 是 PKCE 的原文，state 同 AuthURL。只发请求，不写数据库。client 是这次登录自己的客户端：新号还没有节点，
	// 业务包给它新建一个连接池，不和别的号共用连接。
	// 换令牌失败时返回的错误不含令牌；上游回了非 200 时包着 *HTTPError（authorization code 错、过期）。
	Redeem(ctx context.Context, client *http.Client, code, verifier, state string) (Redeemed, error)
}

// Redeemed 是换到的凭据和号的订阅套餐（显示名，按插件选项 plans 认，例 Plus、Max 20x；认不出为空）。凭据的 State 是 ok。
// 框架把套餐记进库（和“查询额度”时认出的同一处）。
type Redeemed struct {
	Credential Stored
	Plan       string
}
