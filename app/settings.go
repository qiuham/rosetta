package app

import (
	"sync"

	"rosetta/account"
	"rosetta/config"
	"rosetta/sdk/cred"
)

// accountSettings 给执行器“号合并后的平台选项”（11-27 用户定：执行器的值——令牌地址、client_id、scope、提前刷新……——
// 是平台选项，网页能改；以前在 app 里硬注入执行器）。
//
// 号 a 的选项按三层合（options：默认值 → 平台设置 → 号的设置）。号的转换器没有这些值（例：anthropic 的 key 号，选项结构里
// 没有令牌地址）、号的设置不对、或 a 是空的（网页登录时还没有号）时，用平台 oauth 号转换器的前两层（platformOptions）。
// 都拿不到（平台设置不对）时返回 nil，执行器用自己的默认值（official.yaml）。
//
// 执行器只拿到号的几项（cred.Account，没有号的设置），所以按编号找回整个号（find：网关当前快照里的号）。
// 找不到时（不在快照里）只用 cred.Account 里的认证方式、格式，号的设置当作没写。
//
// 取凭据（每个请求都要看提前刷新多久）也调它，所以按号记下结果：配置换了（新的 *config.Config）、号改了（Options、
// Auth、Format 变了）才重算。
type accountSettings struct {
	current  func() *config.Config
	find     func(id string) (account.Account, bool) // nil 时只按 cred.Account
	platform string
	cache    sync.Map // 号编号（空号是 ""）→ settingsEntry
}

type settingsEntry struct {
	cfg                   *config.Config
	auth, format, options string // 算它时号的这几项（变了就重算）
	o                     any
}

func newAccountSettings(current func() *config.Config, platform string, find func(id string) (account.Account, bool)) *accountSettings {
	return &accountSettings{current: current, find: find, platform: platform}
}

// full 按执行器给的号 c 找回整个号（见 accountSettings）。
func (s *accountSettings) full(c cred.Account) account.Account {
	if c.ID == "" {
		return account.Account{}
	}
	if s.find != nil {
		if a, ok := s.find(c.ID); ok {
			return a
		}
	}
	return account.Account{ID: c.ID, Auth: c.Auth, Format: c.Format}
}

// of 见 accountSettings。
func (s *accountSettings) of(c cred.Account) any {
	a := s.full(c)
	cfg := s.current()
	if v, ok := s.cache.Load(a.ID); ok {
		if e := v.(*settingsEntry); e.cfg == cfg && e.auth == string(a.Auth) && e.format == a.Format && e.options == a.Options {
			return e.o
		}
	}
	o := s.compute(cfg, a)
	s.cache.Store(a.ID, &settingsEntry{cfg: cfg, auth: string(a.Auth), format: a.Format, options: a.Options, o: o})
	return o
}

func (s *accountSettings) compute(cfg *config.Config, a account.Account) any {
	if a.ID != "" {
		a.Platform = s.platform
		if e, err := converterOf(a); err == nil {
			if o, err := options(cfg, e, a, nil); err == nil {
				if _, ok := o.(cred.AccountOptions); ok {
					return o
				}
			}
		}
	}
	o, err := platformOptions(cfg, s.platform)
	if err != nil {
		return nil
	}
	return o
}
