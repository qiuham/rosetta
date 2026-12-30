package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"rosetta/account"
	"rosetta/admin"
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
			return "unsupported", "需要配置" + sup.Missing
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
		Credential: llm.QuotaCredential{AccessKeyID: c.QueryAccessKeyID, SecretAccessKey: c.QuerySecretAccessKey}, Now: g.now()}
	sup := p.Quota.QuotaSupport(t)
	if !sup.Supported {
		return nil, t, sup, fmt.Errorf("%w：账号 %s 这个入口不支持查询额度", admin.ErrProbeUnsupported, a.ID)
	}
	if !sup.Ready {
		return nil, t, sup, fmt.Errorf("%w：账号 %s 需要配置%s", admin.ErrProbeUnsupported, a.ID, sup.Missing)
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
	src, t, _, err := g.quotaSourceOf(ctx, info.acct)
	if err != nil {
		return admin.ProbeResult{}, err
	}
	cl, ok := g.accountClient(info.acct)
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("%w：账号 %s 的节点客户端不可用", admin.ErrProbeUnsupported, id)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	sent := g.now()
	reading, err := src.FetchQuota(ctx, cl, t)
	g.probed(id, sent)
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
	if err := g.Store.ReplaceQuota(ctx, id, info.acct.Gen, us, plan); err != nil {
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
