package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/store"
)

// quotaInterval 是后台自动刷新订阅 API key 额度的间隔。
const quotaInterval = 5 * time.Minute

// UsageCapability 见 admin.Deps：按账号的 billing、auth、平台能力和是否配了查询凭据算能查什么。
// queryCred 由调用方从账号状态给（不在这里逐个查凭据，账号列表一次要算全部号）。
func (g *Gateway) UsageCapability(a account.Account, queryCred bool) (string, string) {
	cfg := g.Loader.Current()
	a = resolved(cfg, a)
	switch a.Billing {
	case account.BillingSubscription:
		if a.Auth == account.AuthOAuth {
			if e, err := converterOf(a); err == nil && len(e.Probe) > 0 {
				return "quota", ""
			}
			return "unsupported", ""
		}
		p, ok := platforms[a.Platform]
		if !ok || p.Quota == nil {
			return "unsupported", ""
		}
		sup := p.Quota.QuotaSupport(llm.QuotaTarget{BaseURL: a.BaseURL, Preset: a.Preset,
			Credential: llm.QuotaCredential{Configured: queryCred}})
		if !sup.Supported {
			return "unsupported", ""
		}
		if !sup.Ready {
			return "unsupported", "需要" + sup.Missing
		}
		return "quota", ""
	case account.BillingMetered:
		if _, ok := balanceOf(cfg, a); ok {
			return "balance", ""
		}
		return "unsupported", ""
	}
	return "unsupported", ""
}

// quotaSourceOf 是这个号的订阅额度查询能力。
func (g *Gateway) quotaSourceOf(ctx context.Context, a account.Account) (llm.QuotaSource, llm.QuotaTarget, llm.QuotaSupport, error) {
	p, ok := platforms[a.Platform]
	if !ok || p.Quota == nil {
		return nil, llm.QuotaTarget{}, llm.QuotaSupport{}, fmt.Errorf("%w：账号 %s 的平台不支持订阅额度查询", admin.ErrProbeUnsupported, a.ID)
	}
	c, err := g.Store.Credential(ctx, a.ID)
	if err != nil {
		return nil, llm.QuotaTarget{}, llm.QuotaSupport{}, fmt.Errorf("%w：账号 %s 读取凭据失败", admin.ErrProbeUnsupported, a.ID)
	}
	t := llm.QuotaTarget{BaseURL: a.BaseURL, Preset: a.Preset, APIKey: c.AccessToken,
		Credential: llm.QuotaCredential{OAuthRefreshToken: c.QueryOAuthRefreshToken, OAuthAccessToken: c.QueryOAuthAccessToken, OAuthExpiresAt: c.QueryOAuthExpiresAt}, Now: g.now()}
	sup := p.Quota.QuotaSupport(t)
	if !sup.Supported {
		return nil, t, sup, fmt.Errorf("%w：账号 %s 这个入口不支持查询额度", admin.ErrProbeUnsupported, a.ID)
	}
	if !sup.Ready {
		return nil, t, sup, fmt.Errorf("%w：账号 %s 需要%s", admin.ErrProbeUnsupported, a.ID, sup.Missing)
	}
	return p.Quota, t, sup, nil
}

// probeQuota 查一个订阅 API key 号的额度，写用量（整份替换）和套餐名，回给管理员。
func (g *Gateway) probeQuota(ctx context.Context, id string) (admin.ProbeResult, error) {
	var info nodeInfo
	ok := false
	if m := g.nodes.Load(); m != nil {
		info, ok = (*m)[id]
	}
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("%w：账号 %s 不可用", admin.ErrProbeUnsupported, id)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	// 先拿到这个号的查询锁，再读库里的查询凭据：并发探测时后拿到锁的会读到刚写回的新 OAuth token，不重复刷新旧 refresh token。
	unlock, ok := g.probeLock(ctx, id)
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("账号 %s 正在查询额度，等待超时", id)
	}
	defer unlock()
	src, t, _, err := g.quotaSourceOf(ctx, info.acct)
	if err != nil {
		return admin.ProbeResult{}, err
	}
	cl, ok := g.accountClient(info.acct)
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("%w：账号 %s 的节点客户端不可用", admin.ErrProbeUnsupported, id)
	}
	sent := g.now()
	oldRefresh := t.Credential.OAuthRefreshToken
	reading, err := src.FetchQuota(ctx, cl, t)
	g.probed(id, sent)
	if reading.Credential != nil {
		// 写回刷新后的 OAuth 凭据：不受这次探测超时影响；只在库里的还是旧 refresh token 时写（别复活已解除/重新授权的）。
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		saved, serr := g.Store.ReplaceQueryOAuth(sctx, id, oldRefresh, reading.Credential.OAuthRefreshToken, reading.Credential.OAuthAccessToken, reading.Credential.OAuthExpiresAt)
		scancel()
		switch {
		case serr != nil:
			g.log.Warn("保存 OAuth 查询凭据失败", "account", id, "err", serr)
			if err == nil {
				err = fmt.Errorf("保存 OAuth 查询凭据失败：%w", serr)
			}
		case !saved:
			g.log.Info("OAuth 查询凭据已变化，未写回", "account", id)
		}
	}
	probeAt := func() *string {
		if at, ok := g.LastProbe(id); ok {
			s := at.UTC().Format(time.RFC3339)
			return &s
		}
		return nil
	}
	if err != nil {
		g.log.Info("订阅额度查询失败", "account", id, "err", err)
		return admin.ProbeResult{Status: 0, Usage: []admin.ProbeWindow{}, Error: err.Error(), LastProbeAt: probeAt()}, nil
	}
	if len(reading.Windows) == 0 {
		err := fmt.Errorf("上游没有返回可用的额度窗口")
		g.log.Info("订阅额度查询失败", "account", id, "err", err)
		return admin.ProbeResult{Status: 0, Usage: []admin.ProbeWindow{}, Error: err.Error(), LastProbeAt: probeAt()}, nil
	}
	now := g.now()
	us := make([]store.Usage, 0, len(reading.Windows))
	for _, w := range reading.Windows {
		var reset time.Time
		if w.ResetAt > 0 {
			reset = time.Unix(w.ResetAt, 0)
		}
		us = append(us, store.Usage{Gen: info.acct.Gen, Account: id,
			UsageWindow: store.UsageWindow{Scope: w.Scope, Minutes: w.Minutes, UsedPercent: w.UsedPercent, ResetAt: reset}, SeenAt: now})
	}
	var plan *store.Plan
	if reading.Plan != "" {
		plan = &store.Plan{Account: id, Gen: info.acct.Gen, Name: reading.Plan, SeenAt: now}
	}
	var until *time.Time
	if reading.SubscriptionUntilKnown {
		t := reading.SubscriptionUntil
		until = &t
	}
	if err := g.Store.ReplaceQuota(ctx, id, info.acct.Gen, us, plan, until); err != nil {
		return admin.ProbeResult{}, err
	}
	res := admin.ProbeResult{Status: 200, Usage: windowsOf(reading.Windows), LastProbeAt: probeAt()}
	g.log.Info("订阅额度查询", "account", id, "windows", len(reading.Windows))
	return res, nil
}

func windowsOf(ws []llm.QuotaWindow) []admin.ProbeWindow {
	out := make([]admin.ProbeWindow, 0, len(ws))
	for _, w := range ws {
		pw := admin.ProbeWindow{Scope: w.Scope, Minutes: w.Minutes, WindowKind: llm.QuotaWindowKind(w.Minutes), UsedPercent: w.UsedPercent}
		if w.ResetAt > 0 {
			t := time.Unix(w.ResetAt, 0).UTC().Format(time.RFC3339)
			pw.ResetAt = &t
		}
		out = append(out, pw)
	}
	return out
}

// queryOAuthOf 是账号 id 的 OAuth 查询凭据授权目标（平台额度源实现 QuotaOAuthSource 回调方式，或 QuotaDeviceOAuthSource 设备码方式）。
// 从数据库读账号（不依赖 1 秒才更新的节点快照），刚加号/刚改预设也能马上授权；不在节点快照里时备用一个网页登录客户端。
// queryOAuthAccount 是账号 id 的配置和平台额度源（不查快照、不查客户端）；平台不支持 OAuth 查询凭据时返回错误。
func (g *Gateway) queryOAuthAccount(ctx context.Context, id string) (account.Account, *platformInfo, error) {
	accts, err := g.Store.Accounts(ctx)
	if err != nil {
		return account.Account{}, nil, err
	}
	i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
	if i < 0 {
		return account.Account{}, nil, fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
	}
	a := resolved(g.Loader.Current(), accts[i].Business())
	p, ok := platforms[a.Platform]
	if !ok || p.Quota == nil {
		return account.Account{}, nil, fmt.Errorf("账号 %s 的平台不支持额度查询授权", id)
	}
	if _, ok := p.Quota.(llm.QuotaOAuthSource); !ok {
		if _, ok := p.Quota.(llm.QuotaDeviceOAuthSource); !ok {
			return account.Account{}, nil, fmt.Errorf("账号 %s 的额度查询不支持 OAuth 授权", id)
		}
	}
	return a, p, nil
}

func (g *Gateway) queryOAuthOf(ctx context.Context, id string) (llm.QuotaSource, llm.QuotaTarget, *http.Client, error) {
	a, p, err := g.queryOAuthAccount(ctx, id)
	if err != nil {
		return nil, llm.QuotaTarget{}, nil, err
	}
	t := llm.QuotaTarget{BaseURL: a.BaseURL, Preset: a.Preset, Now: g.now()}
	if sup := p.Quota.QuotaSupport(t); !sup.Supported {
		return nil, llm.QuotaTarget{}, nil, fmt.Errorf("账号 %s 这个入口不支持查询额度", id)
	}
	if m := g.nodes.Load(); m != nil {
		if info, ok := (*m)[id]; ok {
			if cl, ok := g.accountClient(info.acct); ok {
				return p.Quota, t, cl, nil
			}
		}
	}
	http1 := false
	if e, err := converterOf(a); err == nil {
		http1 = e.HTTP1
	}
	return p.Quota, t, g.loginClient(core.Endpoint{HTTP1Only: http1, Proxy: a.Proxy}), nil
}

// QueryOAuthStart 开始账号 id 的 OAuth 查询凭据授权：回调方式返回授权地址；设备码方式向 OAuth 服务申请设备码。
func (g *Gateway) QueryOAuthStart(ctx context.Context, id, state, challenge, redirectURI string) (admin.QueryOAuthStartResult, error) {
	src, t, cl, err := g.queryOAuthOf(ctx, id)
	if err != nil {
		return admin.QueryOAuthStartResult{}, err
	}
	if ds, ok := src.(llm.QuotaDeviceOAuthSource); ok {
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		auth, err := ds.DeviceOAuthStart(ctx, cl, t, challenge)
		if err != nil {
			return admin.QueryOAuthStartResult{}, err
		}
		return admin.QueryOAuthStartResult{URL: auth.URL, Flow: "device", UserCode: auth.UserCode, Pending: auth.Pending, ExpiresAt: auth.ExpiresAt}, nil
	}
	rs, ok := src.(llm.QuotaOAuthSource)
	if !ok {
		return admin.QueryOAuthStartResult{}, fmt.Errorf("账号 %s 的额度查询不支持 OAuth 授权", id)
	}
	u, ok := rs.OAuthAuthorizeURL(t, state, challenge, redirectURI)
	if !ok {
		return admin.QueryOAuthStartResult{}, fmt.Errorf("账号 %s 这个入口不支持 OAuth 授权", id)
	}
	return admin.QueryOAuthStartResult{URL: u}, nil
}

// QueryOAuthFinish 用回调 code + PKCE verifier 换 OAuth 查询凭据并保存。
// 和额度查询/解除授权共用按号锁：锁里重新读账号，换完就保存，不会和“解除授权”交错把凭据又写回去。
func (g *Gateway) QueryOAuthFinish(ctx context.Context, id, code, verifier, redirectURI string) error {
	unlock, ok := g.probeLock(ctx, id)
	if !ok {
		return fmt.Errorf("账号 %s 正在查询额度，等待超时", id)
	}
	defer unlock()
	src, t, cl, err := g.queryOAuthOf(ctx, id)
	if err != nil {
		return err
	}
	rs, ok := src.(llm.QuotaOAuthSource)
	if !ok {
		return fmt.Errorf("账号 %s 的额度查询不支持回调方式 OAuth 授权", id)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cred, err := rs.ExchangeOAuthCode(ctx, cl, t, code, verifier, redirectURI)
	if err != nil {
		return err
	}
	return g.Store.SaveQueryOAuth(ctx, id, cred.OAuthRefreshToken, cred.OAuthAccessToken, cred.OAuthExpiresAt)
}

// QueryOAuthDevicePoll 轮询一次设备码 OAuth 查询凭据授权；授权完成时保存凭据。
// 轮询和保存都在按号锁里（同 QueryOAuthFinish），保存后再放开锁立即查一次额度。
func (g *Gateway) QueryOAuthDevicePoll(ctx context.Context, id, pending, verifier string) (bool, error) {
	unlock, ok := g.probeLock(ctx, id)
	if !ok {
		return false, fmt.Errorf("账号 %s 正在查询额度，等待超时", id)
	}
	done, err := func() (bool, error) {
		defer unlock()
		src, t, cl, err := g.queryOAuthOf(ctx, id)
		if err != nil {
			return false, err
		}
		ds, ok := src.(llm.QuotaDeviceOAuthSource)
		if !ok {
			return false, fmt.Errorf("账号 %s 的额度查询不支持设备码 OAuth 授权", id)
		}
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		cred, done, err := ds.DeviceOAuthPoll(pctx, cl, t, pending, verifier)
		if err != nil || !done {
			return done, err
		}
		return true, g.Store.SaveQueryOAuth(pctx, id, cred.OAuthRefreshToken, cred.OAuthAccessToken, cred.OAuthExpiresAt)
	}()
	if err != nil || !done {
		return done, err
	}
	// 授权后马上查一次：MiniMax 的套餐等级和到期日就在这次 OAuth 查询里出来；失败不影响授权结果。
	g.catchUp(g.Rosters.Current(ctx))
	if res, perr := g.probeQuota(ctx, id); perr != nil {
		g.log.Warn("OAuth 授权后立即查额度失败", "account", id, "err", perr)
	} else if res.Error != "" {
		g.log.Warn("OAuth 授权后立即查额度失败", "account", id, "err", res.Error)
	}
	return true, nil
}

// QueryOAuthClear 清掉账号 id 的 OAuth 查询凭据（阿里云、MiniMax 共用）；和额度查询共用按号锁，免得在途查询把刚清掉的套餐写回来。
func (g *Gateway) QueryOAuthClear(ctx context.Context, id string) error {
	if _, _, err := g.queryOAuthAccount(ctx, id); err != nil {
		return err
	}
	unlock, ok := g.probeLock(ctx, id)
	if !ok {
		return fmt.Errorf("账号 %s 正在查询额度，等待超时", id)
	}
	defer unlock()
	return g.Store.SaveQueryOAuth(ctx, id, "", "", time.Time{})
}

// checkQuotas 在后台定时刷新订阅 API key 号的额度（5 分钟一轮；失败有内存里的重试间隔，不覆盖旧值）。
func (g *Gateway) checkQuotas(ctx context.Context) {
	t := time.NewTicker(balanceTick)
	defer t.Stop()
	tried := map[string]time.Time{} // 这个进程上次试着查的时刻：查失败、缺凭据也不覆盖旧值，靠它隔开重试
	sem := make(chan struct{}, 4)   // 同时最多 4 个查询
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m := g.nodes.Load()
			if m == nil {
				continue
			}
			now := g.now()
			for id := range tried {
				if _, ok := (*m)[id]; !ok {
					delete(tried, id)
				}
			}
			var due []string
			for id, info := range *m {
				a := info.acct
				if a.Billing != account.BillingSubscription || a.Auth != account.AuthAPIKey {
					continue
				}
				if _, ok := platforms[a.Platform]; !ok {
					continue
				}
				if now.Sub(tried[id]) < quotaInterval {
					continue
				}
				if _, _, _, err := g.quotaSourceOf(ctx, a); err != nil {
					// 缺查询凭据或这个入口不支持：5 分钟后再看，不每 30 秒查库。
					tried[id] = now
					continue
				}
				due = append(due, id)
			}
			if len(due) == 0 {
				continue
			}
			usage, err := g.Store.Usage(ctx)
			if err != nil {
				g.log.Warn("后台查订阅额度：读用量失败", "err", err)
				continue
			}
			latest := map[string]time.Time{}
			for _, u := range usage {
				if u.SeenAt.After(latest[u.Account]) {
					latest[u.Account] = u.SeenAt
				}
			}
			for _, id := range due {
				if now.Sub(latest[id]) < quotaInterval {
					continue
				}
				select {
				case sem <- struct{}{}:
				default:
					continue // 同时查的太多，下一轮再查
				}
				tried[id] = now
				go func(id string) {
					defer func() { <-sem }()
					qctx, cancel := context.WithTimeout(ctx, probeTimeout)
					defer cancel()
					if res, err := g.probeQuota(qctx, id); err != nil {
						if !errors.Is(err, admin.ErrProbeUnsupported) {
							g.log.Info("后台查订阅额度失败", "account", id, "err", err)
						}
					} else if res.Error != "" {
						g.log.Info("后台查订阅额度失败", "account", id, "err", res.Error)
					}
				}(id)
			}
		}
	}
}
