// Package app 是组装根：建好全部对象并连起来——配置、数据库、账号、冷却、版本号和模型清单、凭据（auth）、
// 新核心（core.Server）和转换器（conv/*）、应用路由（模型清单、本地数 token、healthz、status、sync）、管理网页。
// cmd/rosetta 只调这里（和 store 的接口），所以命令行里不出现格式名。
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/config"
	convanthropic "rosetta/conv/anthropic"
	"rosetta/conv/antigravity"
	"rosetta/conv/codex"
	"rosetta/core"
	"rosetta/executor/anthropic"
	"rosetta/executor/apikey"
	"rosetta/executor/deepseek"
	"rosetta/executor/google"
	"rosetta/executor/oauth"
	"rosetta/executor/openai"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// Options 是 New 的选项。零值可用。
type Options struct {
	Log    *slog.Logger
	Client *http.Client     // 发上游的客户端：节点的（核心按节点各复制一份）和执行器查版本号的都用它；nil 时按配置 transport 建。测试注入
	Now    func() time.Time // 账号池和执行器的时钟；nil 用 time.Now
	Poll   time.Duration    // 热加载兜底轮询间隔；0 用内核默认
	// AdminFiles 是管理网页的文件；nil 用嵌进程序的（admin.Built）。测试注入
	AdminFiles fs.FS
}

// OpenStore 打开配置 database 指的数据库，没有就建。rosetta serve 和命令行的 account、key、check 都用它。
func OpenStore(cfg *config.Config) (store.Store, error) {
	if cfg.Database == "" {
		return nil, errors.New("rosetta.yaml 没写 database（例如 database: data/rosetta.db）")
	}
	return sqlite.Open(context.Background(), cfg.Database)
}

// CheckCredentials 给 rosetta check 用：打开配置的数据库，按配置临时建执行器，查每个号：平台和设置对不对、凭据在不在。
func CheckCredentials(cfg *config.Config) []error {
	st, err := OpenStore(cfg)
	if err != nil {
		return []error{err}
	}
	defer func() { _ = st.Close() }()
	exs, err := newExecutors(cfg, func() *config.Config { return cfg }, nil, st, Options{}, nil) // 只查凭据，不发请求：不用号的设置
	if err != nil {
		return []error{err}
	}
	return checkCredentials(st, cfg, exs)
}

func checkCredentials(st store.Store, cfg *config.Config, exs map[string]cred.Executor) []error {
	accts, err := st.Accounts(context.Background())
	if err != nil {
		return []error{err}
	}
	var errs []error
	for _, s := range accts {
		if !s.Enabled {
			continue
		}
		a := resolved(cfg, s.Business())
		if err := checkAccount(cfg, a); err != nil {
			errs = append(errs, fmt.Errorf("号 %s：%w", a.ID, err))
			continue
		}
		ex, ok := exs[a.Platform]
		if !ok {
			errs = append(errs, fmt.Errorf("号 %s：%w", a.ID, unknownPlatform(a.Platform)))
			continue
		}
		if err := ex.Check(a.View()); err != nil {
			if _, auth := cred.IsAuth(err); !auth {
				err = fmt.Errorf("号 %s：%w", a.ID, err)
			}
			errs = append(errs, err)
		}
	}
	return errs
}

// newExecutors 建执行器：一个平台一个（平台的转换器登记的 Executor 决定建哪种）。平台的默认地址只在启动时读；
// 号的地址在号上（account.Account.BaseURL）。别的值（令牌地址、client_id、版本号、TLS 档案……）是平台选项，执行器每次从
// 号合并后的选项读（accountSettings），改了马上生效。
// current 取当前生效的配置。find 按号编号找号（执行器只拿到 cred.Account，号的设置要从这里找）；nil 或找不到时只按平台设置。
// usage 收执行器顺路读到的额度（例：Antigravity 拉清单时每个模型的 quotaInfo）；nil 时不收。
func newExecutors(cfg *config.Config, current func() *config.Config, find func(id string) (account.Account, bool), st store.Store, o Options,
	usage func([]store.Usage)) (map[string]cred.Executor, error) {
	if registryErr != nil {
		return nil, registryErr
	}
	exs := map[string]cred.Executor{}
	for _, id := range platformNames() {
		ex, err := newExecutor(current, find, platforms[id], id, cfg.Platforms[id], st, o, usage)
		if err != nil {
			return nil, err
		}
		exs[id] = ex
	}
	return exs, nil
}

// 核心的 Fetcher 就是执行器要的 cred.Fetcher（google 刷新令牌照 TLS 档案握手）。
var _ cred.Fetcher = (*core.Fetcher)(nil)

// newExecutor 按平台的执行器种类建执行器。
// 执行器替号发的请求（刷新、取资料、开通、拉清单）用这个号所在节点的客户端（Gateway.lookup、accountClient），
// 值取这个号合并后的平台选项（accountSettings）。p 是平台，id 是它的编号。
func newExecutor(current func() *config.Config, find func(id string) (account.Account, bool), p *platformInfo, id string,
	ps config.PlatformSettings, st store.Store, o Options,
	usage func([]store.Usage)) (cred.Executor, error) {
	var base string
	if len(p.formats) == 1 {
		base = ps.BaseURLFor(string(p.formats[0]))
	}
	if base == "" {
		base = ps.BaseURL
	}
	if base == "" {
		base = p.baseURL("")
	}
	tokens := oauth.Maker(st, o.Now) // 令牌的读写、刷新租约、合并刷新归框架；执行器只给换令牌的规矩
	set := newAccountSettings(current, id, find)
	switch kind := p.executor; kind {
	case "openai":
		return openai.New(openai.Options{BaseURL: base, NewTokens: tokens, Now: o.Now, Settings: typed(set, codex.Defaults)}), nil
	case "anthropic":
		return anthropic.New(anthropic.Options{BaseURL: base, Creds: st, NewTokens: tokens, Now: o.Now,
			Settings: typed(set, convanthropic.SubDefaults)}), nil
	case "google":
		return google.New(google.Options{BaseURL: base, Creds: st, NewTokens: tokens, Fetch: core.NewFetcher(), Now: o.Now,
			Settings: typed(set, antigravity.Defaults), Usage: usage}), nil
	case "deepseek":
		return deepseek.New(deepseek.Options{Creds: st}), nil
	case "apikey":
		return apikey.New(apikey.Options{Creds: st, Platform: p.Name}), nil
	default:
		return nil, fmt.Errorf("平台 %s 的执行器 %q 不认识（有 openai、anthropic、google、deepseek、apikey）", p.Name, kind)
	}
}

// typed 把 accountSettings 换成执行器要的类型（各平台 oauth 号转换器的选项结构）；拿不到时用第 1 层默认值 def。
func typed[T any](s *accountSettings, def func() T) func(cred.Account) *T {
	d := def()
	return func(a cred.Account) *T {
		if t, ok := s.of(a).(*T); ok {
			return t
		}
		return &d
	}
}

// checkAccount 查号 a（地址已补成生效的）能不能用：平台在、收这种认证方式、格式对、有地址（号、平台设置或平台的默认地址）、代理写法对、
// 请求头里没有转换器的固定头、号的设置（第 3 层）能和上两层一起加载。加号、改号、rosetta check 都用它。
// 不过时返回第一个问题。
func checkAccount(cfg *config.Config, a account.Account) error {
	if ps := checkFields(cfg, a); len(ps) > 0 {
		return errors.New(ps[0].Message)
	}
	return nil
}

// checkFields 同 checkAccount，按项分开报（管理网页的“当场查”按项标红）：项名同 POST /api/accounts 的字段名
// （platform、base_url、format、proxy、headers、options）。平台、认证方式不对时后面的项不查。
func checkFields(cfg *config.Config, a account.Account) []admin.Problem {
	if _, ok := platforms[a.Platform]; ok {
		if ps := normalizeAccount(&a, false); len(ps) > 0 {
			return ps
		}
	}
	e, err := converterOf(a)
	if err != nil {
		return []admin.Problem{{Field: "platform", Message: err.Error()}}
	}
	var ps []admin.Problem
	add := func(field string, err error) {
		if err != nil {
			ps = append(ps, admin.Problem{Field: field, Message: err.Error()})
		}
	}
	p, _ := platforms[a.Platform]
	if len(p.formats) == 1 && a.Format != "" && a.Format != string(e.Format) {
		add("format", fmt.Errorf("平台 %s 只支持格式 %s，不能选择 %q", p.Title, e.Format, a.Format))
	}
	if strings.TrimSpace(a.BaseURL) == "" {
		add("base_url", errors.New("请输入地址"))
	}
	add("proxy", checkProxy(a.Proxy))
	if a.MaxConcurrency < 0 {
		add("max_concurrency", errors.New("并发数不能是负数"))
	}
	for name := range a.Headers {
		for _, f := range p.fixed {
			if strings.EqualFold(name, f) {
				add("headers", fmt.Errorf("请求头 %s 由平台设置，不可修改", f))
			}
		}
	}
	if len(ps) > 0 && ps[len(ps)-1].Field == "headers" {
		return ps // 号的请求头也叠进选项：再查选项会把同一个问题报两遍
	}
	_, err = options(cfg, e, a, resourcesOf(cfg))
	add("options", err)
	return ps
}

// queryCredentialError 是查询凭据校验不过（说给人听），和读库错误分开。
type queryCredentialError struct{ msg string }

func (e queryCredentialError) Error() string { return e.msg }

// checkQueryCredentials 检查查询凭据（阿里云 AccessKey ID/SecretAccessKey）：要么都空、要么都有；只能给 API Key 账号配；
// 里面不能有换行；账号的平台和预设要支持这种查询凭据（目前是阿里云百炼 Token Plan）。a 的地址要先补成生效的。
func checkQueryCredentials(ak, sk string, a account.Account) error {
	if ak == "" && sk == "" {
		return nil
	}
	bad := func(msg string) error { return queryCredentialError{msg} }
	if ak == "" || sk == "" {
		return bad("阿里云 AccessKey ID 和 SecretAccessKey 要一起配置或一起清空")
	}
	if a.Auth != account.AuthAPIKey {
		return bad("只有 API Key 账号能配置查询凭据")
	}
	if strings.ContainsAny(ak, "\r\n") || strings.ContainsAny(sk, "\r\n") {
		return bad("查询凭据里不能有换行")
	}
	if !queryCredentialSupported(a) {
		return bad("这个平台和产品预设不支持配置查询凭据（只有阿里云百炼 Token Plan 能配）")
	}
	return nil
}

// CheckNew 查要新加的号 a（不写库）：名字写法、名字已有，再同 checkFields。a.Auth 空串当作 oauth。
// presetExplicit 为真表示调用方写了 preset（包括空串“不使用预设”），不再按地址自动补预设。
// 管理网页加号对话框“当场查”用它（POST /api/accounts/check），和 AddAccount 同一套检查。
func CheckNew(ctx context.Context, st store.Store, cfg *config.Config, a store.Account, c store.Credential, presetExplicit bool) ([]admin.Problem, error) {
	acct := a.Business()
	if p := normalizeAccount(&acct, !presetExplicit); len(p) > 0 {
		return p, nil
	}
	a.Platform, a.Preset, a.Auth, a.Billing, a.BaseURL, a.Format = acct.Platform, acct.Preset, acct.Auth, acct.Billing, acct.BaseURL, acct.Format
	ra := resolved(cfg, acct)
	var ps []admin.Problem
	if err := checkQueryCredentials(c.QueryAccessKeyID, c.QuerySecretAccessKey, ra); err != nil {
		ps = append(ps, admin.Problem{Field: "query_secret_access_key", Message: err.Error()})
	}
	if err := store.CheckName("名称", a.ID); err != nil {
		ps = append(ps, admin.Problem{Field: "id", Message: err.Error()})
	} else {
		accts, err := st.Accounts(ctx)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(accts, func(x store.Account) bool { return x.ID == a.ID }) {
			ps = append(ps, admin.Problem{Field: "id", Message: "名称 " + a.ID + " 已存在"})
		}
	}
	return append(ps, checkFields(cfg, ra)...), nil
}

// prepareChange 把改动叠到号 id 上、推导预设和计费方式，做和写库前一样的检查（弄错的项按字段返回）。
// 返回写库前的原号和归一化后的新号。
func prepareChange(ctx context.Context, st store.Store, cfg *config.Config, id string, ch store.AccountChange) (store.Account, account.Account, []admin.Problem, error) {
	old, s, err := changed(ctx, st, id, ch)
	if err != nil {
		return old, account.Account{}, nil, err
	}
	a := s.Business()
	// 只改预设、没写计费方式时，按新预设里匹配当前认证方式的默认计费方式推导，不拿旧 billing 硬套新预设；
	// 显式清掉预设时按认证方式默认（API Key 按量，OAuth 订阅）。
	if ch.Preset != nil && ch.Billing == nil {
		if *ch.Preset == "" {
			if a.Auth == account.AuthOAuth {
				a.Billing = account.BillingSubscription
			} else {
				a.Billing = account.BillingMetered
			}
		} else if pr, ok := presetOf(a.Platform, *ch.Preset); ok {
			for _, m := range pr.Modes {
				if m.Auth == string(a.Auth) {
					a.Billing = m.Billing
					break
				}
			}
		}
	}
	// 显式传了 preset（包括空串“不使用预设”）就不按地址自动补预设；没传时也只有原来预设和计费都空才补。
	infer := ch.Preset == nil && a.Preset == "" && a.Billing == ""
	if ps := normalizeAccount(&a, infer); len(ps) > 0 {
		return old, a, ps, nil
	}
	return old, a, checkFields(cfg, resolved(cfg, a)), nil
}

// validateChangeQueryCredentials 校验改动后的查询凭据：和库里已有的合并后按 checkQueryCredentials 查。
// 改预设或计费方式时也要查（换到不支持查询凭据的预设时得一起清掉）。
func validateChangeQueryCredentials(ctx context.Context, st store.Store, cfg *config.Config, id string, ch store.AccountChange, acct account.Account) (store.AccountChange, error) {
	cur, err := st.Credential(ctx, id)
	if err != nil {
		return ch, err
	}
	ak, sk := cur.QueryAccessKeyID, cur.QuerySecretAccessKey
	if ch.QueryAccessKeyID != nil {
		ak = *ch.QueryAccessKeyID
	}
	if ch.QuerySecretAccessKey != nil {
		sk = *ch.QuerySecretAccessKey
	}
	if err := checkQueryCredentials(ak, sk, resolved(cfg, acct)); err != nil {
		return ch, err
	}
	if ch.QueryAccessKeyID != nil || ch.QuerySecretAccessKey != nil {
		ch.QueryAccessKeyID, ch.QuerySecretAccessKey = &ak, &sk
	}
	return ch, nil
}

// CheckChange 查对号 id 的改动 ch（不写库），同 UpdateAccount 写库前的检查。号没有时返回 store.ErrNotFound。
func CheckChange(ctx context.Context, st store.Store, cfg *config.Config, id string, ch store.AccountChange) ([]admin.Problem, error) {
	_, acct, ps, err := prepareChange(ctx, st, cfg, id, ch)
	if err != nil {
		return nil, err
	}
	if len(ps) > 0 {
		return ps, nil
	}
	if _, err := validateChangeQueryCredentials(ctx, st, cfg, id, ch, acct); err != nil {
		var qe queryCredentialError
		if errors.As(err, &qe) {
			return []admin.Problem{{Field: "query_secret_access_key", Message: qe.msg}}, nil
		}
		return nil, err
	}
	return nil, nil
}

// AddAccount 查要加的号，补齐凭据，写进数据库（rosetta account add 和管理网页的导入、登录都用它）：
// 名字的写法见 store.CheckName；平台、认证方式、格式、地址、代理、请求头、号的设置见 checkAccount（a.Auth 空串当作 oauth）。
// presetExplicit 同 CheckNew。
func AddAccount(ctx context.Context, st store.Store, cfg *config.Config, a store.Account, c store.Credential, presetExplicit bool) error {
	if err := store.CheckName("名称", a.ID); err != nil {
		return err
	}
	acct := a.Business()
	if ps := normalizeAccount(&acct, !presetExplicit); len(ps) > 0 {
		return errors.New(ps[0].Message)
	}
	a.Auth, a.Billing, a.Preset, a.BaseURL = acct.Auth, acct.Billing, acct.Preset, acct.BaseURL
	ra := resolved(cfg, acct)
	if err := checkQueryCredentials(c.QueryAccessKeyID, c.QuerySecretAccessKey, ra); err != nil {
		return err
	}
	if err := checkAccount(cfg, ra); err != nil {
		return err
	}
	if p, _ := platforms[a.Platform]; a.Auth == account.AuthOAuth && p.executor == "openai" {
		c = openai.FillCredential(c)
	}
	a.Enabled = true
	return st.AddAccount(ctx, a, c)
}

// UpdateAccount 改号的设置（rosetta account set 和管理网页的“设置”用它）：先把改动叠到号现在的值上，
// 和加号同一套检查（checkAccount），过了才写进数据库。号没有时返回 store.ErrNotFound。
func UpdateAccount(ctx context.Context, st store.Store, cfg *config.Config, id string, ch store.AccountChange) error {
	_, acct, ps, err := prepareChange(ctx, st, cfg, id, ch)
	if err != nil {
		return err
	}
	if len(ps) > 0 {
		return errors.New(ps[0].Message)
	}
	ch, err = validateChangeQueryCredentials(ctx, st, cfg, id, ch, acct)
	if err != nil {
		return err
	}
	if ch.Preset != nil {
		p := acct.Preset
		ch.Preset = &p
		if ch.Billing == nil {
			b := acct.Billing
			ch.Billing = &b
		}
	}
	if ch.Billing != nil {
		b := acct.Billing
		ch.Billing = &b
	}
	return st.UpdateAccount(ctx, id, ch)
}

// changed 是号 id 叠上改动 ch 以后的样子（不写库），同时返回叠改动前的号。号没有时返回 store.ErrNotFound。
func changed(ctx context.Context, st store.Store, id string, ch store.AccountChange) (store.Account, store.Account, error) {
	accts, err := st.Accounts(ctx)
	if err != nil {
		return store.Account{}, store.Account{}, err
	}
	i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
	if i < 0 {
		return store.Account{}, store.Account{}, fmt.Errorf("号 %s：%w", id, store.ErrNotFound)
	}
	old := accts[i]
	a := old
	for _, f := range []struct {
		dst *string
		src *string
	}{{&a.Note, ch.Note}, {&a.Proxy, ch.Proxy}, {&a.BaseURL, ch.BaseURL}, {&a.Format, ch.Format},
		{&a.Preset, ch.Preset}, {&a.Options, ch.Options}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if ch.Billing != nil {
		a.Billing = *ch.Billing
	}
	if ch.DisableCooling != nil {
		a.DisableCooling = *ch.DisableCooling
	}
	if ch.Headers != nil {
		a.Headers = *ch.Headers
	}
	return old, a, nil
}

// LoadConfig 读一次配置目录（命令行用）：rosetta.yaml 能解析，每个平台的平台设置能按平台的转换器加载、校验。
func LoadConfig(dir string) (*config.Config, error) {
	return checkedConfig(config.Load(dir, Wiring))
}

// checkedConfig 给读好的配置加上组装根的检查（checkOptions，和热加载用的是同一个）。
func checkedConfig(cfg *config.Config, err error) (*config.Config, error) {
	if err != nil {
		return nil, err
	}
	if err := checkOptions(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// CheckConverted 给离线转换用：还没换上的 rosetta.yaml（内容 text）和数据库 database 能不能直接用。
// 配置同 LoadConfig（资源从 dir 读，含入口冲突）；账号同 checkFields，停用的也查，有问题的号一次列全。
// 只查设置，不查凭据：要重新登录的号照样能转换。
func CheckConverted(ctx context.Context, dir string, text []byte, database string) error {
	cfg, err := checkedConfig(config.LoadText(dir, text, Wiring))
	if err != nil {
		return fmt.Errorf("转换后的配置加载不了：%w", err)
	}
	st, err := sqlite.Open(ctx, database)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	accts, err := st.Accounts(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, a := range accts {
		for _, p := range checkFields(cfg, resolved(cfg, a.Business())) {
			errs = append(errs, fmt.Errorf("账号 %s（平台 %s）的 %s：%s", a.ID, a.Platform, p.Field, p.Message))
		}
	}
	return errors.Join(errs...)
}
