// Package google 是 Google 的执行器（配置 executor: google），现在接 Antigravity（Cloud Code 的 v1internal 接口），
// 吃 antigravity 格式（codec/antigravity）。号的凭据类型是 oauth：Google 登录得到的令牌。计划见 docs/plan-antigravity.md 第四节。
//
// 本包做格式包不做的几件和账号有关的事：
//   - 令牌：读、快过期时刷新（executor/oauth 公用的那一套；本包只写怎么换令牌，refresh.go）；
//   - 项目编号：凭据里没有时第一次用开通（loadCodeAssist、onboardUser），写回数据库（project.go）；
//   - 请求体外层补 project、requestId；
//   - 请求头：默认身份（User-Agent 带 {version}）、固定头；
//   - 版本号（manifest）和模型清单（fetchAvailableModels），在 sync.go。
//
// 刷新令牌照官方 agy 1.5.16 的样本（refresh.go）；别的上游的样子照 CPA、sub2api 源码，没用真请求核实（plan-antigravity.md 第十节）。本包从不打印令牌；错误文字里也不带。
package google

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	conv "rosetta/conv/antigravity"
	"rosetta/sdk/cred"
)

// DefaultBaseURL 是号和平台设置都没写地址时的地址（单独用执行器时，例如测试）。网关里地址是号的生效地址。
// daily：CPA 全部号默认用它（antigravity_executor_request.go 第 649 到 656 行），sub2api 付费号用它。
// 免费号要写 prod（https://cloudcode-pa.googleapis.com）：sub2api 说免费号的令牌发到 daily 会回 401（plan-antigravity.md 2.1）。
const DefaultBaseURL = "https://daily-cloudcode-pa.googleapis.com"

// Options 是执行器的选项。
type Options struct {
	BaseURL   string
	Creds     Store            // 凭据存哪（框架给）；必须给
	NewTokens cred.NewTokens   // 建令牌管家（框架给）；必须给
	Fetch     cred.Fetcher     // 按 TLS 档案发刷新请求（框架的核心给）；必须给
	Now       func() time.Time // nil 时用 time.Now
	// Settings 是号 acct 合并后的平台选项（antigravity 的选项：版本号 client_version、令牌地址、client_id、TLS 档案……，
	// conv/antigravity 的 AccountAPI），框架给。登录时还没有号，acct 是空的。nil 时用默认值（official.yaml）。
	// 刷新令牌照选项 tls 的档案建连接（和主请求同一份）；档案为空时用 Go 标准库。
	Settings func(acct cred.Account) *conv.Options
	// Usage 收拉模型清单时顺路读到的额度（每个模型的 quotaInfo，sync.go）；nil 时不交。app 给的是记进数据库。
	Usage func([]cred.Usage)
}

// Store 读写凭据，框架实现（rosetta/store.Store 满足它）。令牌和项目编号分开写，互不覆盖（plan-antigravity.md 4.5）。
type Store interface {
	cred.Store
	SaveProjectID(ctx context.Context, account, slot, projectID string) error
}

// Executor 是 Google 执行器。并发安全。
type Executor struct {
	opt    Options
	tokens cred.Tokens

	mu       sync.Mutex
	projects map[string]*provision // 按账号名：正在进行的开通
	pollWait time.Duration         // onboardUser 回 done=false 时等多久再问；0 时用选项 onboard_wait（测试改短）
}

var (
	_ cred.Executor       = (*Executor)(nil)
	_ cred.ModelLister    = (*Executor)(nil)
	_ cred.AccountOptions = (*conv.Options)(nil)
)

// New 建一个执行器。opt.Creds、opt.NewTokens、opt.Fetch 必须给。
func New(opt Options) *Executor {
	opt.BaseURL = strings.TrimRight(or(opt.BaseURL, DefaultBaseURL), "/")
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Settings == nil {
		def := conv.Defaults()
		opt.Settings = func(cred.Account) *conv.Options { return &def }
	}
	e := &Executor{opt: opt, projects: map[string]*provision{}}
	e.tokens = opt.NewTokens(cred.TokenRules{Exchange: e.exchange, ExpiresAt: expiresAt,
		Skew: func(acct cred.Account) time.Duration { return seconds(e.api(acct).RefreshSkew) }})
	return e
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// expiresAt 是令牌的过期时刻。Google 的 access token 不是 JWT，读不出过期时刻：凭据里没写、或没有 access token 时
// 当作早就过期，第一次用就刷新（plan-antigravity.md 4.2）。
func expiresAt(c cred.Stored) time.Time {
	if c.ExpiresAt.IsZero() || c.AccessToken == "" {
		return time.Unix(0, 0)
	}
	return c.ExpiresAt
}

// headers 叠出请求头并写固定头 Authorization、Content-Type。发对话、拉清单、loadCodeAssist 都用它。
func (e *Executor) headers(acct cred.Account, c cred.Stored) http.Header {
	h := cred.MergeHeaders(e.api(acct).APIHeaders, acct.Headers, e.version(acct))
	h.Set("Authorization", "Bearer "+c.AccessToken)
	h.Set("Content-Type", "application/json")
	return h
}

// api 是号 acct 合并后的平台选项里替号发请求用的值（AccountAPI）。
func (e *Executor) api(acct cred.Account) *conv.AccountAPI { return e.opt.Settings(acct).API() }

// version 是号 acct 生效的版本号（平台选项 client_version）。
func (e *Executor) version(acct cred.Account) string { return e.opt.Settings(acct).ClientVersion }

// seconds 把选项里的秒数换成时长。
func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

// Check 见 cred.Executor：读凭据、看状态和内存拦截，不发请求。
func (e *Executor) Check(acct cred.Account) error {
	_, err := e.tokens.Usable(context.Background(), acct)
	return err
}
