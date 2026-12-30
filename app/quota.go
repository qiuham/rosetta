package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/core"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/store"
)

// quotaInterval 是后台自动刷新订阅套餐额度的间隔。
const quotaInterval = 5 * time.Minute

// slotsOf 是账号所属预设声明的凭据槽位。账号没选预设、或预设没登记时，按账号的认证/计费给一个默认推理槽位。
func slotsOf(a account.Account) []reg.CredentialSlot {
	if pr, ok := presetOf(a.Platform, a.Preset); ok && len(pr.Slots) > 0 {
		return pr.Slots
	}
	if a.Auth == account.AuthOAuth {
		return []reg.CredentialSlot{reg.OAuthSlot(nil, reg.CapInference, reg.CapModels, reg.CapQuota, reg.CapPlan)}
	}
	caps := []string{reg.CapInference, reg.CapModels}
	if a.Billing == account.BillingMetered {
		caps = append(caps, reg.CapBalance)
	}
	return []reg.CredentialSlot{reg.APIKeySlot(nil, caps...)}
}

// inferenceSlotFor 是预设里唯一带 inference 能力的槽位。
func inferenceSlotFor(slots []reg.CredentialSlot) (reg.CredentialSlot, bool) {
	return slotWithCap(slots, reg.CapInference)
}

func slotByID(slots []reg.CredentialSlot, id string) (reg.CredentialSlot, bool) {
	for _, sl := range slots {
		if sl.ID == id {
			return sl, true
		}
	}
	return reg.CredentialSlot{}, false
}

func slotWithCap(slots []reg.CredentialSlot, capability string) (reg.CredentialSlot, bool) {
	for _, sl := range slots {
		if slices.Contains(sl.Capabilities, capability) {
			return sl, true
		}
	}
	return reg.CredentialSlot{}, false
}

func bindingMap(bs []store.CredentialBinding) map[string]store.CredentialBinding {
	m := make(map[string]store.CredentialBinding, len(bs))
	for _, b := range bs {
		m[b.Slot] = b
	}
	return m
}

func bindingReady(b store.CredentialBinding) bool {
	return b.State == store.StateOK && (b.RefreshToken != "" || b.AccessToken != "")
}

func quotaOAuthFlowSupported(p *platformInfo, flow string) bool {
	if p == nil || p.Quota == nil {
		return false
	}
	switch flow {
	case reg.FlowDevice:
		_, ok := p.Quota.(llm.QuotaDeviceOAuthSource)
		return ok
	case reg.FlowRedirect:
		_, ok := p.Quota.(llm.QuotaOAuthSource)
		return ok
	}
	return false
}

// quotaOAuthSlotFor 是额度查询会用到的查询 OAuth 槽位（带额度/套餐/到期能力的非推理 OAuth 槽位）。
// 例 MiniMax：额度窗口用推理槽位 API Key，套餐/到期用这个查询 OAuth 凭据，所以查询输入里两者一起给适配器。
// 没声明这些能力的槽位不取，免得无关槽位被拿去刷令牌或占租约。
func quotaOAuthSlotFor(slots []reg.CredentialSlot) (reg.CredentialSlot, bool) {
	for _, sl := range slots {
		if sl.Kind != reg.OAuth || (sl.Flow != reg.FlowRedirect && sl.Flow != reg.FlowDevice) {
			continue
		}
		if slices.ContainsFunc(sl.Capabilities, func(c string) bool {
			return c == reg.CapQuota || c == reg.CapPlan || c == reg.CapSubscriptionUntil
		}) {
			return sl, true
		}
	}
	return reg.CredentialSlot{}, false
}

// quotaTargetOf 用账号的凭据绑定组装额度查询输入：推理槽位的凭据 + 指定（空则按能力挑一个）查询 OAuth 槽位的凭据。
func quotaTargetOf(a account.Account, slots []reg.CredentialSlot, bindings []store.CredentialBinding, now time.Time, oauthSlotID string) llm.QuotaTarget {
	t := llm.QuotaTarget{BaseURL: a.BaseURL, Preset: a.Preset, Now: now}
	by := bindingMap(bindings)
	inf := a.InferenceSlot
	if inf == "" {
		if sl, ok := inferenceSlotFor(slots); ok {
			inf = sl.ID
		}
	}
	if b, ok := by[inf]; ok && b.Kind == reg.APIKey && bindingReady(b) {
		t.APIKey = b.AccessToken
	}
	if oauthSlotID == "" {
		if sl, ok := quotaOAuthSlotFor(slots); ok {
			oauthSlotID = sl.ID
		}
	}
	if oauthSlotID != "" {
		if b, ok := by[oauthSlotID]; ok && bindingReady(b) && (b.RefreshToken != "" || b.AccessToken != "") {
			t.Credential = llm.QuotaCredential{OAuthRefreshToken: b.RefreshToken, OAuthAccessToken: b.AccessToken,
				OAuthExpiresAt: b.ExpiresAt, Configured: true}
		}
	}
	return t
}

func stampOf(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.In(beijing).Format(time.RFC3339)
	return &s
}

// DescribeAccount 是管理接口账号列表的凭据/能力投影：静态槽位声明 + 运行时绑定状态 + 入口支持情况。
// 能力 = 槽位声明 ∩ 入口支持 ∩ 凭据就绪；前端不自己判断平台或能力。
func (g *Gateway) DescribeAccount(a account.Account, bindings []store.CredentialBinding) admin.AccountCredentialView {
	cfg := g.Loader.Current()
	a = resolved(cfg, a)
	slots := slotsOf(a)
	by := bindingMap(bindings)
	p := platforms[a.Platform]
	now := g.now()
	target := quotaTargetOf(a, slots, bindings, now, "")
	var quotaSup llm.QuotaSupport
	if p != nil && p.Quota != nil {
		quotaSup = p.Quota.QuotaSupport(target)
	}
	converterQuota := false
	if e, err := converterOf(a); err == nil && len(e.Probe) > 0 {
		converterQuota = true
	}
	_, hasBalance := balanceOf(cfg, a)

	// supportForSlot 按槽位自己的凭据算额度入口是否支持；不同 OAuth 槽位互不串。
	supportForSlot := func(sl reg.CredentialSlot) llm.QuotaSupport {
		if sl.Kind == reg.OAuth && (sl.Flow == reg.FlowRedirect || sl.Flow == reg.FlowDevice) {
			ts := target
			ts.Credential = llm.QuotaCredential{}
			if b, ok := by[sl.ID]; ok && bindingReady(b) {
				ts.Credential = llm.QuotaCredential{OAuthRefreshToken: b.RefreshToken, OAuthAccessToken: b.AccessToken, OAuthExpiresAt: b.ExpiresAt, Configured: true}
			}
			if p != nil && p.Quota != nil {
				return p.Quota.QuotaSupport(ts)
			}
			return llm.QuotaSupport{}
		}
		return quotaSup
	}
	supportsQuota := func(sl reg.CredentialSlot) bool {
		if !slices.ContainsFunc(sl.Capabilities, func(c string) bool {
			return c == reg.CapQuota || c == reg.CapPlan || c == reg.CapSubscriptionUntil
		}) {
			return true
		}
		switch sl.Flow {
		case reg.FlowLogin:
			return converterQuota
		case reg.FlowRedirect, reg.FlowDevice:
			return p != nil && p.Quota != nil && supportForSlot(sl).Supported
		default:
			return p != nil && p.Quota != nil && quotaSup.Supported
		}
	}

	view := admin.AccountCredentialView{Credentials: []admin.CredentialDoc{}, UsageCapability: "unsupported"}
	for _, sl := range slots {
		doc := admin.CredentialDoc{Slot: sl.ID, Title: sl.Title, Kind: sl.Kind, Flow: sl.Flow, Required: sl.Required,
			Capabilities: []string{}, DefaultWindows: append([]int{}, sl.DefaultWindows...), Purpose: sl.Purpose}
		if b, ok := by[sl.ID]; ok {
			doc.Configured = b.RefreshToken != "" || b.AccessToken != ""
			doc.State = b.State
			doc.Ready = bindingReady(b)
			doc.ExpiresAt = stampOf(b.ExpiresAt)
			doc.RefreshedAt = stampOf(b.Refreshed.At)
			doc.RefreshError = b.Refreshed.Error
		}
		if doc.Ready {
			for _, c := range sl.Capabilities {
				if c == reg.CapQuota || c == reg.CapPlan || c == reg.CapSubscriptionUntil {
					if !supportsQuota(sl) {
						continue
					}
				}
				if c == reg.CapBalance && !hasBalance {
					continue
				}
				doc.Capabilities = append(doc.Capabilities, c)
			}
		}
		switch sl.Flow {
		case reg.FlowLogin:
			_, ok := g.executors[a.Platform].(cred.Login)
			doc.CanAuthorize = ok
		case reg.FlowRedirect, reg.FlowDevice:
			doc.CanAuthorize = supportForSlot(sl).Supported && quotaOAuthFlowSupported(p, sl.Flow)
		}
		doc.CanRemove = doc.Configured && !sl.Required
		switch {
		case !doc.Configured:
			if sl.Required {
				doc.Missing = "缺少推理凭据"
			} else if doc.CanAuthorize {
				doc.Missing = "需要" + sl.Title + " 授权"
			}
		case !doc.Ready:
			doc.Missing = "凭据不可用"
		}
		view.Credentials = append(view.Credentials, doc)
	}
	for _, d := range view.Credentials {
		if slices.Contains(d.Capabilities, reg.CapQuota) {
			view.UsageCapability = "quota"
			break
		}
		if slices.Contains(d.Capabilities, reg.CapBalance) {
			view.UsageCapability = "balance"
		}
	}
	if view.UsageCapability == "unsupported" && a.Billing == account.BillingSubscription {
		if sl, ok := slotWithCap(slots, reg.CapQuota); ok && supportsQuota(sl) {
			if b, exists := by[sl.ID]; !exists || !bindingReady(b) {
				switch {
				case !quotaSup.Ready && quotaSup.Missing != "":
					view.UsageHint = "需要" + quotaSup.Missing
				case sl.Required:
					view.UsageHint = "推理凭据不可用"
				default:
					view.UsageHint = "需要" + sl.Title + " 授权"
				}
			} else if !quotaSup.Ready && quotaSup.Missing != "" {
				view.UsageHint = "需要" + quotaSup.Missing
			}
		}
	}
	return view
}

// quotaSourceOf 是这个号的订阅额度查询能力。
func (g *Gateway) quotaSourceOf(ctx context.Context, a account.Account) (llm.QuotaSource, llm.QuotaTarget, llm.QuotaSupport, error) {
	p, ok := platforms[a.Platform]
	if !ok || p.Quota == nil {
		return nil, llm.QuotaTarget{}, llm.QuotaSupport{}, fmt.Errorf("%w：账号 %s 的平台不支持订阅额度查询", admin.ErrProbeUnsupported, a.ID)
	}
	bindings, err := g.Store.Credentials(ctx, a.ID)
	if err != nil {
		return nil, llm.QuotaTarget{}, llm.QuotaSupport{}, fmt.Errorf("%w：账号 %s 读取凭据失败", admin.ErrProbeUnsupported, a.ID)
	}
	t := quotaTargetOf(a, slotsOf(a), bindings, g.now(), "")
	sup := p.Quota.QuotaSupport(t)
	if !sup.Supported {
		return nil, t, sup, fmt.Errorf("%w：账号 %s 这个入口不支持查询额度", admin.ErrProbeUnsupported, a.ID)
	}
	if !sup.Ready {
		return nil, t, sup, fmt.Errorf("%w：账号 %s 需要%s", admin.ErrProbeUnsupported, a.ID, sup.Missing)
	}
	return p.Quota, t, sup, nil
}

// probeQuota 查一个订阅 API key 号的额度，写用量（按来源槽位整份替换）、套餐名和订阅到期，回给管理员。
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
	// 查询 OAuth 槽位刷新令牌走数据库租约（按账号、槽位），新旧进程交班时也不会同时拿旧 refresh token 去刷。
	if sl, ok := quotaOAuthSlotFor(slotsOf(info.acct)); ok {
		if b, err := g.Store.CredentialSlot(ctx, id, sl.ID); err == nil && b.RefreshToken != "" {
			holder := fmt.Sprintf("probe-%d-%d", os.Getpid(), time.Now().UnixNano())
			if err := g.acquireCredentialLease(ctx, id, sl.ID, holder); err != nil {
				return admin.ProbeResult{}, err
			}
			defer func() {
				rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_ = g.Store.ReleaseRefreshLease(rctx, id, sl.ID, holder)
			}()
		}
	}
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
	slots := slotsOf(info.acct)
	oauthSlot, _ := quotaOAuthSlotFor(slots)
	if reading.Credential != nil && oauthSlot.ID != "" {
		// 写回刷新后的 OAuth 凭据：不受这次探测超时影响；只在库里的还是旧 refresh token 时写（别复活已解除/重新授权的）。
		sctx, scancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		saved, serr := g.Store.ReplaceSlotCredential(sctx, id, oauthSlot.ID, oldRefresh, reading.Credential.OAuthRefreshToken, reading.Credential.OAuthAccessToken, reading.Credential.OAuthExpiresAt)
		scancel()
		switch {
		case serr != nil:
			g.log.Warn("保存 OAuth 凭据失败", "account", id, "slot", oauthSlot.ID, "err", serr)
			if err == nil {
				err = fmt.Errorf("保存 OAuth 凭据失败：%w", serr)
			}
		case !saved:
			g.log.Info("OAuth 凭据已变化，未写回", "account", id, "slot", oauthSlot.ID)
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
	usageSlot, ok := slotWithCap(slots, reg.CapQuota)
	if !ok {
		inf, _ := inferenceSlotFor(slots)
		usageSlot = inf
	}
	planSlot, ok := slotWithCap(slots, reg.CapPlan)
	if !ok {
		if sl, ok2 := slotWithCap(slots, reg.CapSubscriptionUntil); ok2 {
			planSlot = sl
		} else {
			planSlot = usageSlot
		}
	}
	us := make([]store.Usage, 0, len(reading.Windows))
	for _, w := range reading.Windows {
		var reset time.Time
		if w.ResetAt > 0 {
			reset = time.Unix(w.ResetAt, 0)
		}
		us = append(us, store.Usage{Gen: info.acct.Gen, Account: id, SourceSlot: usageSlot.ID,
			UsageWindow: store.UsageWindow{Scope: w.Scope, Minutes: w.Minutes, UsedPercent: w.UsedPercent, ResetAt: reset}, SeenAt: now})
	}
	if !g.accountSettingsCurrent(ctx, id, info.acct) {
		return admin.ProbeResult{}, fmt.Errorf("账号 %s 的设置已变化，这次查询结果作废", id)
	}
	q := store.QuotaSnapshot{Account: id, Gen: info.acct.Gen, SourceSlot: usageSlot.ID, Usage: us,
		PlanSourceSlot: planSlot.ID, PlanKnown: reading.PlanKnown, Plan: reading.Plan,
		UntilKnown: reading.SubscriptionUntilKnown, SubscriptionUntil: reading.SubscriptionUntil, SeenAt: now}
	if err := g.Store.ReplaceQuota(ctx, q); err != nil {
		return admin.ProbeResult{}, err
	}
	res := admin.ProbeResult{Status: 200, Usage: windowsOf(reading.Windows), LastProbeAt: probeAt()}
	g.log.Info("订阅额度查询", "account", id, "windows", len(reading.Windows))
	return res, nil
}

// accountSettingsCurrent 报告账号当前的（生效）配置是否还和这次探测开始时快照里的一样：改预设/计费/地址后旧结果作废。
func (g *Gateway) accountSettingsCurrent(ctx context.Context, id string, want account.Account) bool {
	accts, err := g.Store.Accounts(ctx)
	if err != nil {
		return false
	}
	i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
	if i < 0 {
		return false
	}
	cur := resolved(g.Loader.Current(), accts[i].Business())
	return cur.Gen == want.Gen && cur.Preset == want.Preset && cur.InferenceSlot == want.InferenceSlot &&
		cur.Billing == want.Billing && cur.Auth == want.Auth && cur.BaseURL == want.BaseURL && cur.Format == want.Format
}

// acquireCredentialLease 等一个账号的凭据槽位租约（最多到 ctx 结束）。
func (g *Gateway) acquireCredentialLease(ctx context.Context, account, slot, holder string) error {
	for {
		now := g.now()
		ok, err := g.Store.AcquireRefreshLease(ctx, account, slot, holder, now, now.Add(2*probeTimeout))
		if err != nil {
			return err
		}
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("账号 %s 的凭据槽位 %s 正在被另一个进程使用，等待超时", account, slot)
		case <-time.After(200 * time.Millisecond):
		}
	}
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

// credentialAuthTarget 是账号 id 的一个 OAuth 凭据槽位的授权目标和客户端。
// 从数据库读账号（不依赖 1 秒才更新的节点快照），刚加号/刚改预设也能马上授权；不在节点快照里时备用一个网页登录客户端。
func (g *Gateway) credentialAuthTarget(ctx context.Context, id, slot string) (account.Account, *platformInfo, llm.QuotaSource, llm.QuotaTarget, *http.Client, error) {
	accts, err := g.Store.Accounts(ctx)
	if err != nil {
		return account.Account{}, nil, nil, llm.QuotaTarget{}, nil, err
	}
	i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
	if i < 0 {
		return account.Account{}, nil, nil, llm.QuotaTarget{}, nil, fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
	}
	a := resolved(g.Loader.Current(), accts[i].Business())
	p, ok := platforms[a.Platform]
	if !ok || p.Quota == nil {
		return a, nil, nil, llm.QuotaTarget{}, nil, fmt.Errorf("账号 %s 的平台不支持凭据授权", id)
	}
	sl, ok := slotByID(slotsOf(a), slot)
	if !ok {
		return a, nil, nil, llm.QuotaTarget{}, nil, fmt.Errorf("账号 %s 没有凭据槽位 %s", id, slot)
	}
	if sl.Kind != reg.OAuth || (sl.Flow != reg.FlowRedirect && sl.Flow != reg.FlowDevice) {
		return a, nil, nil, llm.QuotaTarget{}, nil, fmt.Errorf("凭据槽位 %s 不是可查询授权的 OAuth 槽位", slot)
	}
	if !quotaOAuthFlowSupported(p, sl.Flow) {
		return a, nil, nil, llm.QuotaTarget{}, nil, fmt.Errorf("账号 %s 的凭据槽位 %s 不支持这种授权方式", id, slot)
	}
	bindings, err := g.Store.Credentials(ctx, id)
	if err != nil {
		return a, nil, nil, llm.QuotaTarget{}, nil, fmt.Errorf("账号 %s 读取凭据失败：%w", id, err)
	}
	t := quotaTargetOf(a, slotsOf(a), bindings, g.now(), slot)
	if sup := p.Quota.QuotaSupport(t); !sup.Supported {
		return a, nil, nil, llm.QuotaTarget{}, nil, fmt.Errorf("账号 %s 这个入口不支持查询额度", id)
	}
	if m := g.nodes.Load(); m != nil {
		if info, ok := (*m)[id]; ok {
			if cl, ok := g.accountClient(info.acct); ok {
				return a, p, p.Quota, t, cl, nil
			}
		}
	}
	http1 := false
	if e, err := converterOf(a); err == nil {
		http1 = e.HTTP1
	}
	return a, p, p.Quota, t, g.loginClient(core.Endpoint{HTTP1Only: http1, Proxy: a.Proxy}), nil
}

// credentialAccountSlot 从数据库读账号并校验槽位存在（不依赖 1 秒才更新的节点快照）。
func (g *Gateway) credentialAccountSlot(ctx context.Context, id, slot string) (account.Account, *platformInfo, reg.CredentialSlot, error) {
	accts, err := g.Store.Accounts(ctx)
	if err != nil {
		return account.Account{}, nil, reg.CredentialSlot{}, err
	}
	i := slices.IndexFunc(accts, func(a store.Account) bool { return a.ID == id })
	if i < 0 {
		return account.Account{}, nil, reg.CredentialSlot{}, fmt.Errorf("账号 %s：%w", id, store.ErrNotFound)
	}
	a := resolved(g.Loader.Current(), accts[i].Business())
	p, ok := platforms[a.Platform]
	if !ok {
		return a, nil, reg.CredentialSlot{}, fmt.Errorf("账号 %s 的平台 %s 不存在", id, a.Platform)
	}
	sl, ok := slotByID(slotsOf(a), slot)
	if !ok {
		return a, p, reg.CredentialSlot{}, fmt.Errorf("账号 %s 没有凭据槽位 %s", id, slot)
	}
	return a, p, sl, nil
}

// CredentialAuthorizeStart 开始账号 id 的一个 OAuth 槽位授权：
// 平台网页登录槽位返回执行器的授权地址；查询 OAuth 槽位返回回调授权地址或设备码。
func (g *Gateway) CredentialAuthorizeStart(ctx context.Context, id, slot, state, challenge, redirectURI string) (admin.CredentialAuthorizeStartResult, error) {
	a, _, sl, err := g.credentialAccountSlot(ctx, id, slot)
	if err != nil {
		return admin.CredentialAuthorizeStartResult{}, err
	}
	if sl.Kind != reg.OAuth {
		return admin.CredentialAuthorizeStartResult{}, fmt.Errorf("凭据槽位 %s 不是 OAuth 槽位", slot)
	}
	switch sl.Flow {
	case reg.FlowLogin:
		login, _, err := g.login(a.Platform, a.Proxy)
		if err != nil {
			return admin.CredentialAuthorizeStartResult{}, err
		}
		return admin.CredentialAuthorizeStartResult{URL: login.AuthURL(state, challenge), Flow: reg.FlowLogin}, nil
	case reg.FlowRedirect, reg.FlowDevice:
		_, _, src, t, cl, err := g.credentialAuthTarget(ctx, id, slot)
		if err != nil {
			return admin.CredentialAuthorizeStartResult{}, err
		}
		if ds, ok := src.(llm.QuotaDeviceOAuthSource); ok && sl.Flow == reg.FlowDevice {
			ctx, cancel := context.WithTimeout(ctx, probeTimeout)
			defer cancel()
			auth, err := ds.DeviceOAuthStart(ctx, cl, t, challenge)
			if err != nil {
				return admin.CredentialAuthorizeStartResult{}, err
			}
			return admin.CredentialAuthorizeStartResult{URL: auth.URL, Flow: reg.FlowDevice, UserCode: auth.UserCode, Pending: auth.Pending, ExpiresAt: auth.ExpiresAt}, nil
		}
		rs, ok := src.(llm.QuotaOAuthSource)
		if !ok {
			return admin.CredentialAuthorizeStartResult{}, fmt.Errorf("账号 %s 的凭据槽位 %s 不支持这种授权", id, slot)
		}
		u, ok := rs.OAuthAuthorizeURL(t, state, challenge, redirectURI)
		if !ok {
			return admin.CredentialAuthorizeStartResult{}, fmt.Errorf("账号 %s 这个入口不支持 OAuth 授权", id)
		}
		return admin.CredentialAuthorizeStartResult{URL: u, Flow: reg.FlowRedirect}, nil
	default:
		return admin.CredentialAuthorizeStartResult{}, fmt.Errorf("凭据槽位 %s 的授权方式 %q 不支持", slot, sl.Flow)
	}
}

// CredentialAuthorizeFinish 用回调 code + PKCE verifier 换 OAuth 凭据并保存进这个槽位。
// 平台登录槽位走执行器登录（校验还是同一个号后写回推理槽位）；查询槽位走额度源的 OAuth 交换。
// 和额度查询/解除授权共用按号锁：锁里重新读账号，换完就保存，不会和“解除授权”交错把凭据又写回去。
func (g *Gateway) CredentialAuthorizeFinish(ctx context.Context, id, slot, code, verifier, state, redirectURI string) (admin.CredentialAuthorizeFinishResult, error) {
	unlock, ok := g.probeLock(ctx, id)
	if !ok {
		return admin.CredentialAuthorizeFinishResult{}, fmt.Errorf("账号 %s 正在查询额度，等待超时", id)
	}
	defer unlock()
	a, _, sl, err := g.credentialAccountSlot(ctx, id, slot)
	if err != nil {
		return admin.CredentialAuthorizeFinishResult{}, err
	}
	if sl.Flow == reg.FlowLogin {
		login, client, err := g.login(a.Platform, a.Proxy)
		if err != nil {
			return admin.CredentialAuthorizeFinishResult{}, err
		}
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		got, err := login.Redeem(ctx, client, code, verifier, state)
		if err != nil {
			return admin.CredentialAuthorizeFinishResult{}, err
		}
		cur, err := g.Store.Credential(ctx, id, slot)
		if err != nil {
			return admin.CredentialAuthorizeFinishResult{}, err
		}
		if cred.Conflict(cur, got.Credential) {
			return admin.CredentialAuthorizeFinishResult{}, cred.ErrOtherAccount
		}
		if err := g.Relogin(ctx, id, slot, got.Credential); err != nil {
			return admin.CredentialAuthorizeFinishResult{}, err
		}
		if got.Plan != "" {
			if err := g.Store.SavePlans(ctx, []store.Plan{{Account: id, Gen: a.Gen, SourceSlot: slot, Name: got.Plan, SeenAt: g.now()}}); err != nil {
				g.log.Warn("记登录时认出的套餐", "account", id, "slot", slot, "err", err)
			}
		}
		return admin.CredentialAuthorizeFinishResult{Email: got.Credential.Email, Plan: got.Plan}, nil
	}
	_, _, src, t, cl, err := g.credentialAuthTarget(ctx, id, slot)
	if err != nil {
		return admin.CredentialAuthorizeFinishResult{}, err
	}
	rs, ok := src.(llm.QuotaOAuthSource)
	if !ok {
		return admin.CredentialAuthorizeFinishResult{}, fmt.Errorf("账号 %s 的凭据槽位 %s 不支持回调方式 OAuth 授权", id, slot)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cred, err := rs.ExchangeOAuthCode(ctx, cl, t, code, verifier, redirectURI)
	if err != nil {
		return admin.CredentialAuthorizeFinishResult{}, err
	}
	if err := g.Store.SaveSlotCredential(ctx, id, slot, string(account.AuthOAuth), store.Credential{AccessToken: cred.OAuthAccessToken, RefreshToken: cred.OAuthRefreshToken, ExpiresAt: cred.OAuthExpiresAt, State: store.StateOK}); err != nil {
		return admin.CredentialAuthorizeFinishResult{}, err
	}
	return admin.CredentialAuthorizeFinishResult{}, nil
}

// CredentialAuthorizePoll 轮询一次设备码 OAuth 授权；授权完成时保存凭据。
// 轮询和保存都在按号锁里（同 CredentialAuthorizeFinish），保存后再放开锁立即查一次额度。
func (g *Gateway) CredentialAuthorizePoll(ctx context.Context, id, slot, pending, verifier string) (bool, error) {
	unlock, ok := g.probeLock(ctx, id)
	if !ok {
		return false, fmt.Errorf("账号 %s 正在查询额度，等待超时", id)
	}
	done, err := func() (bool, error) {
		defer unlock()
		_, _, sl, err := g.credentialAccountSlot(ctx, id, slot)
		if err != nil {
			return false, err
		}
		if sl.Flow != reg.FlowDevice {
			return false, fmt.Errorf("账号 %s 的凭据槽位 %s 不支持设备码 OAuth 授权", id, slot)
		}
		_, _, src, t, cl, err := g.credentialAuthTarget(ctx, id, slot)
		if err != nil {
			return false, err
		}
		ds, ok := src.(llm.QuotaDeviceOAuthSource)
		if !ok {
			return false, fmt.Errorf("账号 %s 的凭据槽位 %s 不支持设备码 OAuth 授权", id, slot)
		}
		pctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		cred, done, err := ds.DeviceOAuthPoll(pctx, cl, t, pending, verifier)
		if err != nil || !done {
			return done, err
		}
		return true, g.Store.SaveSlotCredential(pctx, id, slot, string(account.AuthOAuth), store.Credential{AccessToken: cred.OAuthAccessToken, RefreshToken: cred.OAuthRefreshToken, ExpiresAt: cred.OAuthExpiresAt, State: store.StateOK})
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

// CredentialDelete 解除账号 id 的一个非必需凭据槽位（删掉这个槽位的 token 和它来源的套餐/用量/点数）；
// 和额度查询共用按号锁，免得在途查询把刚清掉的数据写回来。
func (g *Gateway) CredentialDelete(ctx context.Context, id, slot string) error {
	_, _, sl, err := g.credentialAccountSlot(ctx, id, slot)
	if err != nil {
		return err
	}
	if sl.Required {
		return fmt.Errorf("推理凭据槽位 %s 不能单独解除，删号请删除账号", slot)
	}
	unlock, ok := g.probeLock(ctx, id)
	if !ok {
		return fmt.Errorf("账号 %s 正在查询额度，等待超时", id)
	}
	defer unlock()
	holder := fmt.Sprintf("delete-%d-%d", os.Getpid(), time.Now().UnixNano())
	if err := g.acquireCredentialLease(ctx, id, slot, holder); err != nil {
		return err
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = g.Store.ReleaseRefreshLease(rctx, id, slot, holder)
	}()
	return g.Store.DeleteSlotCredential(ctx, id, slot)
}

// checkQuotas 在后台定时刷新订阅套餐号的额度（5 分钟一轮；失败有内存里的重试间隔，不覆盖旧值）。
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
				if a.Billing != account.BillingSubscription {
					continue
				}
				p, ok := platforms[a.Platform]
				if !ok || p.Quota == nil {
					continue
				}
				if _, ok := slotWithCap(slotsOf(a), reg.CapQuota); !ok {
					continue
				}
				if e, err := converterOf(a); err == nil && len(e.Probe) > 0 {
					continue // 转换器探测的额度走 Probe/请求回复，不在这个后台循环里查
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
