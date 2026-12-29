// Package anthropic 是 Anthropic 的执行器（配置 executor: anthropic），吃 claude 格式。
// 入口也是 claude 格式（Claude Code），所以请求走同格式直接转发（docs/host.md 5.6），请求体不改。
//
// 接两种号，按号的凭据类型选鉴权头和默认身份：
//
//	apikey  官方 api key。POST {base_url}/v1/messages?beta=true，鉴权头 x-api-key，默认身份只有 anthropic-version: 2023-06-01
//	        （https://platform.claude.com/docs/en/api/overview、/versioning）。
//	oauth   Claude 订阅号（Pro、Max）。同一个地址，鉴权头 Authorization: Bearer，anthropic-beta 一定带 oauth-2025-04-20，
//	        拉模型清单的头是平台选项 api_headers（User-Agent 带 {version}）。令牌快过期或上游回 401 时刷新（oauth.go）。
//
// oauth 号的 anthropic-beta 再合并 oauth-2025-04-20。
// 出处逐项见 docs/host.md 21.2。查 Claude Code 最新版本号、拉模型清单在 sync.go。
// 本包从不打印 key 和令牌；错误文字里也不带。
package anthropic

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	conv "rosetta/conv/anthropic"
	"rosetta/sdk/cred"
)

// DefaultBaseURL 是号和平台设置都没写地址时的地址（单独用执行器时，例如测试）。网关里地址是号的生效地址。
const DefaultBaseURL = "https://api.anthropic.com"

// APIVersion 是默认身份里的 anthropic-version。不跟最新的 2026-10-21 走：
// 那一版发 temperature、top_p、top_k 任何一个都回 400（plan-features.md 3.6 注意）。
const APIVersion = "2023-06-01"

// OAuth 号的 anthropic-beta 必须带的值，和它通常跟在后面的 Claude Code 值。
const (
	BetaOAuth      = "oauth-2025-04-20"
	BetaClaudeCode = "claude-code-20250219"
)

// APIKeyProfile 是 apikey 号的默认身份（请求头的第①层）。配置的各层头和 ④ 规则能盖掉。
var APIKeyProfile = map[string]string{"Anthropic-Version": APIVersion}

// Options 是执行器的选项。
type Options struct {
	BaseURL   string
	Creds     Store            // 凭据存哪（框架给）；必须给
	NewTokens cred.NewTokens   // 建 oauth 号的令牌管家（框架给）；必须给
	Now       func() time.Time // nil 时用 time.Now
	// Settings 是号 acct 合并后的平台选项（anthropic-sub 的选项：版本号 client_version、令牌地址、client_id……，
	// conv/anthropic 的 AccountAPI），框架给。登录时还没有号，acct 是空的。nil 时用默认值（official.yaml）。
	Settings func(acct cred.Account) *conv.SubOptions
}

// Executor 是 Anthropic 执行器。并发安全。
type Executor struct {
	opt    Options
	tokens cred.Tokens // oauth 号的令牌
}

var (
	_ cred.Executor       = (*Executor)(nil)
	_ cred.ModelLister    = (*Executor)(nil)
	_ cred.AccountOptions = (*conv.SubOptions)(nil)
)

// New 建一个执行器。opt.Creds、opt.NewTokens 必须给。
func New(opt Options) *Executor {
	if opt.BaseURL == "" {
		opt.BaseURL = DefaultBaseURL
	}
	opt.BaseURL = strings.TrimRight(opt.BaseURL, "/")
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Settings == nil {
		def := conv.SubDefaults()
		opt.Settings = func(cred.Account) *conv.SubOptions { return &def }
	}
	e := &Executor{opt: opt}
	e.tokens = opt.NewTokens(cred.TokenRules{Exchange: e.exchange,
		Skew: func(acct cred.Account) time.Duration { return seconds(e.api(acct).RefreshSkew) }, Plan: e.plan})
	return e
}

// headers 按号的凭据类型叠出请求头并写固定头。发对话和拉模型清单都用它。oauth 号的令牌快过期时先刷新（用 client 发）。
func (e *Executor) headers(ctx context.Context, client *http.Client, acct cred.Account) (http.Header, error) {
	switch acct.Auth {
	case cred.AuthAPIKey:
		key, err := cred.APIKey(ctx, e.opt.Creds, acct)
		if err != nil {
			return nil, err
		}
		h := cred.MergeHeaders(APIKeyProfile, acct.Headers, "")
		SetFixed(h, key)
		return h, nil
	case cred.AuthOAuth:
		c, err := e.tokens.Token(ctx, acct, client)
		if err != nil {
			return nil, err
		}
		h := cred.MergeHeaders(e.api(acct).APIHeaders, acct.Headers, e.version(acct))
		h.Set("Anthropic-Beta", withOAuthBeta(h.Get("Anthropic-Beta")))
		h.Set("Authorization", "Bearer "+c.AccessToken)
		h.Set("Content-Type", "application/json")
		h.Set("Accept", "application/json")
		return h, nil
	}
	return nil, fmt.Errorf("anthropic 执行器不接凭据类型 %q（账号 %s）", acct.Auth, acct.ID)
}

// withOAuthBeta 保证 anthropic-beta 里有 oauth-2025-04-20：没有就插在 claude-code-20250219 后面，
// 没有 claude-code-20250219 时放第一个。两家都这样做（sub2api gateway_upstream_request.go 第 395 行 getBetaHeader、
// CPA claude_executor_request.go 第 740 行 withClaudeOAuthCredentialBetas）。别的值和顺序不动。
// 不补 extended-cache-ttl-2025-04-11：sub2api 对真 Claude Code 客户端不补（gateway_upstream_request.go 第 590 到 608 行：不伪装时只走 getBetaHeader 补 oauth 值）；
// CPA 补，但要先认出子代理、探测、辅助请求再决定补不补（第 1289 到 1298 行），靠的是猜请求的样子。照 sub2api，少一层猜测。
// 例子：claude-code-20250219,interleaved-thinking-2025-05-14 → claude-code-20250219,oauth-2025-04-20,interleaved-thinking-2025-05-14。
func withOAuthBeta(v string) string {
	parts := strings.Split(v, ",")
	at := 0
	for i, p := range parts {
		p = strings.TrimSpace(p)
		if p == BetaOAuth {
			return v
		}
		if p == BetaClaudeCode && at == 0 {
			at = i + 1
		}
	}
	if strings.TrimSpace(v) == "" {
		return BetaOAuth
	}
	out := make([]string, 0, len(parts)+1)
	out = append(out, parts[:at]...)
	out = append(out, BetaOAuth)
	return strings.Join(append(out, parts[at:]...), ",")
}

// api 是号 acct 合并后的平台选项里替号发请求用的值（AccountAPI）。
func (e *Executor) api(acct cred.Account) *conv.AccountAPI { return e.opt.Settings(acct).API() }

// version 是号 acct 生效的版本号（平台选项 client_version）。
func (e *Executor) version(acct cred.Account) string { return e.opt.Settings(acct).ClientVersion }

// seconds 把选项里的秒数换成时长。
func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

// SetFixed 写 claude 格式 api key 的固定头：X-Api-Key、Content-Type、Accept（官方 SDK 流式也发 application/json）。
// compatible 执行器的 claude 格式也用它。
func SetFixed(h http.Header, key string) {
	h.Set("X-Api-Key", key)
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
}

// Check 见 cred.Executor：凭据在、状态正常、没被拦住，不发请求。
func (e *Executor) Check(acct cred.Account) error {
	ctx := context.Background()
	if acct.Auth == cred.AuthOAuth {
		_, err := e.tokens.Usable(ctx, acct)
		return err
	}
	_, err := cred.APIKey(ctx, e.opt.Creds, acct)
	return err
}
