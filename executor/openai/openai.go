// Package openai 是 OpenAI 的执行器（配置 executor: openai）。现在只接 oauth 号：Codex 订阅（ChatGPT 账号登录）。
//
// 地址、请求头、令牌刷新照设计稿 5.9 和 CPA、sub2api 源码，逐项对照见 docs/host.md 10.6。
// 这里管凭据（cred.go：令牌写成凭据槽的值；读取、刷新、拦截在 executor/oauth，这里只写怎么换令牌 refresh.go）、
// 拉模型清单（sync.go）。发对话请求、读用量头在转换器 conv/codex。
// 地址、client_id、请求头等值是平台选项（conv/codex 的 AccountAPI，默认值在 conv/codex/official.yaml），从号合并后的选项读。
// 本包从不打印令牌；错误文字里也不带令牌。
package openai

import (
	"context"
	"net/http"
	"strings"
	"time"

	conv "rosetta/conv/codex"
	"rosetta/sdk/cred"
)

// DefaultBaseURL 是号和平台设置都没写地址时的地址（单独用执行器时，例如测试）。网关里地址是号的生效地址。
// 发 POST {BaseURL}/responses，GET {BaseURL}/models。
const DefaultBaseURL = "https://chatgpt.com/backend-api/codex"

// Options 是执行器的选项。
type Options struct {
	BaseURL   string
	NewTokens cred.NewTokens   // 建令牌管家（框架给）；必须给
	Now       func() time.Time // nil 时用 time.Now
	// Settings 是号 acct 合并后的平台选项（codex 的选项：版本号 client_version、令牌地址、client_id……，conv/codex 的
	// AccountAPI）。登录时还没有号，acct 是空的。nil 时用默认值（official.yaml）。
	Settings func(acct cred.Account) *conv.Options
}

// Executor 是 OpenAI 执行器。并发安全。
type Executor struct {
	opt    Options
	tokens cred.Tokens
}

var (
	_ cred.Executor       = (*Executor)(nil)
	_ cred.ModelLister    = (*Executor)(nil)
	_ cred.AccountOptions = (*conv.Options)(nil)
)

// New 建一个执行器。opt.NewTokens 必须给。
func New(opt Options) *Executor {
	if opt.BaseURL == "" {
		opt.BaseURL = DefaultBaseURL
	}
	opt.BaseURL = strings.TrimRight(opt.BaseURL, "/")
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Settings == nil {
		def := conv.Defaults()
		opt.Settings = func(cred.Account) *conv.Options { return &def }
	}
	e := &Executor{opt: opt}
	e.tokens = opt.NewTokens(cred.TokenRules{Exchange: e.exchange, ExpiresAt: expiresAt,
		Skew: func(acct cred.Account) time.Duration { return time.Duration(e.api(acct).RefreshSkew) * time.Second },
		Plan: func(_ context.Context, _ *http.Client, acct cred.Account, c cred.Stored) string {
			return e.plan(acct, c)
		}})
	return e
}

// setAuth 写令牌头：Authorization、Chatgpt-Account-Id（知道才写）。发对话和拉模型清单都用它。
func setAuth(h http.Header, c cred.Stored) {
	h.Set("Authorization", "Bearer "+c.AccessToken)
	if id := accountID(c); id != "" {
		h.Set("Chatgpt-Account-Id", id)
	}
}

// Check 见 cred.Executor：读凭据、看状态和内存拦截，不发请求。
func (e *Executor) Check(acct cred.Account) error {
	_, err := e.tokens.Usable(context.Background(), acct)
	return err
}

// api 是号 acct 合并后的平台选项里替号发请求用的值（AccountAPI）。
func (e *Executor) api(acct cred.Account) *conv.AccountAPI { return e.opt.Settings(acct).API() }

// version 是号 acct 生效的版本号（平台选项 client_version）。
func (e *Executor) version(acct cred.Account) string { return e.opt.Settings(acct).ClientVersion }
