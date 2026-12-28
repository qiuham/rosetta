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
	ctx := context.Background()
	st, err := sqlite.Open(ctx, cfg.Database)
	if err != nil {
		return nil, err
	}
	if err := migrateStore(ctx, st, cfg); err != nil {
		_ = st.Close()
		return nil, err
	}
	return st, nil
}

// CheckCredentials 给 rosetta check 用：打开配置的数据库，按配置临时建执行器，查每个号：插件和设置对不对、凭据在不在。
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
		if s.Plugin == "" {
			errs = append(errs, fmt.Errorf("号 %s 还没迁移（迁移前属于上游 %s）：跑 rosetta migrate <配置目录>", s.ID, s.Legacy))
			continue
		}
		a := resolved(cfg, s.Business())
		if err := checkAccount(cfg, a); err != nil {
			errs = append(errs, fmt.Errorf("号 %s：%w", a.ID, err))
			continue
		}
		ex, ok := exs[a.Plugin]
		if !ok {
			errs = append(errs, fmt.Errorf("号 %s：%w", a.ID, unknownPlugin(cfg, a.Plugin)))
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

// newExecutors 建执行器：一个插件一个（插件的转换器登记的 Executor 决定建哪种）。插件的默认地址只在启动时读；
// 号的地址在号上（account.Account.BaseURL）。别的值（令牌地址、client_id、版本号、TLS 档案……）是插件选项，执行器每次从
// 号合并后的选项读（accountSettings），改了马上生效。
// current 取当前生效的配置。find 按号编号找号（执行器只拿到 cred.Account，号的设置要从这里找）；nil 或找不到时只按插件设置。
// usage 收执行器顺路读到的额度（例：Antigravity 拉清单时每个模型的 quotaInfo）；nil 时不收。
func newExecutors(cfg *config.Config, current func() *config.Config, find func(id string) (account.Account, bool), st store.Store, o Options,
	usage func([]store.Usage)) (map[string]cred.Executor, error) {
	if registryErr != nil {
		return nil, registryErr
	}
	exs := map[string]cred.Executor{}
	for _, id := range pluginIDs(cfg) {
		ex, err := newExecutor(current, find, plugins[cfg.PluginTypes[id]], id, cfg.SettingsOf(id), st, o, usage)
		if err != nil {
			return nil, err
		}
		exs[id] = ex
	}
	return exs, nil
}

// 核心的 Fetcher 就是执行器要的 cred.Fetcher（google 刷新令牌照 TLS 档案握手）。
var _ cred.Fetcher = (*core.Fetcher)(nil)

// newExecutor 按插件的执行器种类建执行器。
// 执行器替号发的请求（刷新、取资料、开通、拉清单）用这个号所在节点的客户端（Gateway.lookup、accountClient），
// 值取这个号合并后的插件选项（accountSettings）。p 是插件，id 是它的编号。
func newExecutor(current func() *config.Config, find func(id string) (account.Account, bool), p *pluginInfo, id string,
	ps config.PluginSettings, st store.Store, o Options,
	usage func([]store.Usage)) (cred.Executor, error) {
	base := ps.BaseURL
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
	default:
		return nil, fmt.Errorf("插件 %s 的执行器 %q 不认识（有 openai、anthropic、google、deepseek）", p.Name, kind)
	}
}

// typed 把 accountSettings 换成执行器要的类型（各插件 oauth 号转换器的选项结构）；拿不到时用第 1 层默认值 def。
func typed[T any](s *accountSettings, def func() T) func(cred.Account) *T {
	d := def()
	return func(a cred.Account) *T {
		if t, ok := s.of(a).(*T); ok {
			return t
		}
		return &d
	}
}

// checkAccount 查号 a（地址已补成生效的）能不能用：插件在、收这种认证方式、格式对、有地址（号、插件设置或插件的默认地址）、代理写法对、
// 请求头里没有转换器的固定头、号的设置（第 3 层）能和上两层一起加载。加号、改号、rosetta check 都用它。
// 不过时返回第一个问题。
func checkAccount(cfg *config.Config, a account.Account) error {
	if ps := checkFields(cfg, a); len(ps) > 0 {
		return errors.New(ps[0].Message)
	}
	return nil
}

// checkFields 同 checkAccount，按项分开报（管理网页的“当场查”按项标红）：项名同 POST /api/accounts 的字段名
// （plugin、platform、base_url、format、proxy、headers、options）。插件、认证方式不对时后面的项不查。
func checkFields(cfg *config.Config, a account.Account) []admin.Problem {
	e, err := converterOf(cfg, a)
	if err != nil {
		return []admin.Problem{{Field: "plugin", Message: err.Error()}}
	}
	var ps []admin.Problem
	add := func(field string, err error) {
		if err != nil {
			ps = append(ps, admin.Problem{Field: field, Message: err.Error()})
		}
	}
	p, _ := pluginOf(cfg, a.Plugin)
	add("platform", checkPlatform(cfg, p, a))
	if len(p.formats) == 1 && a.Format != "" && a.Format != string(e.Format) {
		add("format", fmt.Errorf("插件 %s 只支持格式 %s，不能选择 %q", p.Title, e.Format, a.Format))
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
				add("headers", fmt.Errorf("请求头 %s 由插件设置，不可修改", f))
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

// CheckNew 查要新加的号 a（不写库）：名字写法、名字已有，再同 checkFields。a.Auth 空串当作 oauth。
// 管理网页加号对话框“当场查”用它（POST /api/accounts/check），和 AddAccount 同一套检查。
func CheckNew(ctx context.Context, st store.Store, cfg *config.Config, a store.Account) ([]admin.Problem, error) {
	if a.Auth == "" {
		a.Auth = account.AuthOAuth
	}
	var ps []admin.Problem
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
	return append(ps, checkFields(cfg, resolved(cfg, a.Business()))...), nil
}

// CheckChange 查对号 id 的改动 ch（不写库），同 UpdateAccount 写库前的检查。号没有时返回 store.ErrNotFound。
func CheckChange(ctx context.Context, st store.Store, cfg *config.Config, id string, ch store.AccountChange) ([]admin.Problem, error) {
	a, err := changed(ctx, st, id, ch)
	if err != nil {
		return nil, err
	}
	return checkFields(cfg, resolved(cfg, a.Business())), nil
}

// AddAccount 查要加的号，补齐凭据，写进数据库（rosetta account add 和管理网页的导入、登录都用它）：
// 名字的写法见 store.CheckName；插件、认证方式、格式、地址、代理、请求头、号的设置见 checkAccount（a.Auth 空串当作 oauth）；
// 凭据按执行器补齐（例如从令牌里读过期时刻）。号默认启用。没写插件、写了平台时用适用这个平台的插件（只有一个时）；
// 插件只适用一个平台时号的平台记它（号总记着平台：网页按平台分）。
func AddAccount(ctx context.Context, st store.Store, cfg *config.Config, a store.Account, c store.Credential) error {
	if err := store.CheckName("名称", a.ID); err != nil {
		return err
	}
	if a.Auth == "" {
		a.Auth = account.AuthOAuth
	}
	a.Legacy = ""
	if err := fillPlatform(cfg, &a); err != nil {
		return err
	}
	if err := checkAccount(cfg, resolved(cfg, a.Business())); err != nil {
		return err
	}
	if p, _ := pluginOf(cfg, a.Plugin); a.Auth == account.AuthOAuth && p.executor == "openai" {
		c = openai.FillCredential(c)
	}
	a.Enabled = true
	return st.AddAccount(ctx, a, c)
}

// fillPlatform 补号 a 的插件和平台：没写插件、写了平台时用适用这个平台的插件（一个平台可以有几个插件：几个时报错，要写插件）；
// 插件只适用一个平台、号没写平台时记它。
func fillPlatform(cfg *config.Config, a *store.Account) error {
	if a.Plugin == "" && a.Platform != "" {
		var hit []string
		for _, id := range pluginIDs(cfg) {
			names, err := applicable(cfg, id)
			if err != nil {
				return err
			}
			if slices.Contains(names, a.Platform) {
				hit = append(hit, id)
			}
		}
		switch len(hit) {
		case 0:
			return fmt.Errorf("没有适用平台 %s 的插件", a.Platform)
		case 1:
			a.Plugin = hit[0]
		default:
			return fmt.Errorf("平台 %s 有几个插件（%s），请写插件", a.Platform, strings.Join(hit, "、"))
		}
	}
	if _, ok := pluginOf(cfg, a.Plugin); ok && a.Platform == "" {
		names, err := applicable(cfg, a.Plugin)
		if err != nil {
			return err
		}
		if len(names) == 1 {
			a.Platform = names[0]
		}
	}
	return nil
}

// ErrFixed 是改号时动了建号后不能改的项（插件、认证方式）。
var ErrFixed = errors.New("插件和认证方式建号后不能改（要换就删号重加）")

// UpdateAccount 改号的设置（rosetta account set 和管理网页的“设置”用它）：先把改动叠到号现在的值上，
// 和加号同一套检查（checkAccount），过了才写进数据库。号没有时返回 store.ErrNotFound。
func UpdateAccount(ctx context.Context, st store.Store, cfg *config.Config, id string, ch store.AccountChange) error {
	a, err := changed(ctx, st, id, ch)
	if err != nil {
		return err
	}
	if err := checkAccount(cfg, resolved(cfg, a.Business())); err != nil {
		return err
	}
	return st.UpdateAccount(ctx, id, ch)
}

// changed 是号 id 叠上改动 ch 以后的样子（不写库）。号没有时返回 store.ErrNotFound；没迁移的号报错。
func changed(ctx context.Context, st store.Store, id string, ch store.AccountChange) (store.Account, error) {
	accts, err := st.Accounts(ctx)
	if err != nil {
		return store.Account{}, err
	}
	i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
	if i < 0 {
		return store.Account{}, fmt.Errorf("号 %s：%w", id, store.ErrNotFound)
	}
	a := accts[i]
	if a.Plugin == "" {
		return store.Account{}, fmt.Errorf("号 %s 还没迁移成插件：先跑 rosetta migrate <配置目录>", id)
	}
	for _, f := range []struct {
		dst *string
		src *string
	}{{&a.Note, ch.Note}, {&a.Proxy, ch.Proxy}, {&a.BaseURL, ch.BaseURL}, {&a.Format, ch.Format}, {&a.Platform, ch.Platform},
		{&a.Options, ch.Options}} {
		if f.src != nil {
			*f.dst = *f.src
		}
	}
	if ch.DisableCooling != nil {
		a.DisableCooling = *ch.DisableCooling
	}
	if ch.Headers != nil {
		a.Headers = *ch.Headers
	}
	return a, nil
}

// LoadConfig 读一次配置目录（命令行用）：rosetta.yaml 能解析，每个插件的插件设置能按插件的转换器加载、校验。
func LoadConfig(dir string) (*config.Config, error) {
	if registryErr != nil {
		return nil, registryErr
	}
	cfg, err := config.Load(dir, Wiring)
	if err != nil {
		return nil, err
	}
	if err := checkOptions(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}
