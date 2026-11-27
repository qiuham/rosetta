package app

import (
	"context"
	"fmt"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/config"
	"rosetta/executor/deepseek"
	"rosetta/sdk/llm"
	"rosetta/store"
)

// API key 号的账户余额（v4-billing，用户 11-27 提）。
//
// 查：号卡片上点“查询额度”（同订阅号的按钮，Probe）。号的余额查询（llm.BalanceQuery）由选项 balance 和号的平台合出（balanceOf）；
// 没有余额接口的号（智谱、MiniMax、Anthropic API key……）和以前一样回 admin.ErrProbeUnsupported，网页不显示按钮。
// 请求由插件 deepseek 的执行器发（executor/deepseek balance.go）：和拉模型清单一样是管理请求，用号所在节点的客户端（代理同号）。
// 不走核心：余额接口的鉴权头是 Authorization: Bearer，claude 格式的号对话的凭据槽是 x-api-key，对不上。
// 存：store.Credits 的 Balance、Currency、BalanceAt（和订阅号的重置卡同一行）。查失败不改存的余额。
//
// 只手动查，不自动查（同 11-24 定的额度探测：官方客户端不会自己查余额）。sub2api 有周期检测（cn_provider_balance_check_service.go，
// 默认 10 分钟）和余额不足时停调，这里没做（报告里写了）。

// balanceOf 是号 a（地址补好的）的余额查询：插件选项 balance（默认值在插件的 official.yaml，号、插件设置能改）。
// 没有接口时第二个返回值是 false。例：DeepSeek 号、选项没改 → {/user/balance, balance_infos.0.total_balance, …, 界线 10、0.5}。
func balanceOf(cfg *config.Config, a account.Account) (llm.BalanceQuery, bool) {
	e, err := converterOf(cfg, a)
	if err != nil {
		return llm.BalanceQuery{}, false
	}
	o, err := options(cfg, e, a, resourcesOf(cfg))
	if err != nil {
		return llm.BalanceQuery{}, false
	}
	bo, ok := o.(llm.BalanceOptions)
	if !ok {
		return llm.BalanceQuery{}, false
	}
	q := *bo.BalanceOptions()
	return q, q.Path != ""
}

// BalanceQuery 是号 a 的余额界线（管理接口账号列表的 balance_query）；没有余额查询时 false。
func (g *Gateway) BalanceQuery(a account.Account) (admin.BalanceQuery, bool) {
	cfg := g.Loader.Current()
	q, ok := balanceOf(cfg, resolved(cfg, a))
	return admin.BalanceQuery{WarnBelow: q.WarnBelow, LowBelow: q.LowBelow}, ok
}

// queryBalance 查号 a 的余额，查到了记进数据库。上游的错误写在结果的 Error 里（同查额度），不算接口失败。
// 没有余额接口时返回 admin.ErrProbeUnsupported。
func (g *Gateway) queryBalance(ctx context.Context, a account.Account) (admin.ProbeResult, error) {
	q, ok := balanceOf(g.Loader.Current(), a)
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("%w：号 %s 没有查额度的请求（只有 Claude、ChatGPT、Google 登录的号和有余额接口的 API key 号有）",
			admin.ErrProbeUnsupported, a.ID)
	}
	ex, err := g.executorOf(a.Plugin)
	if err != nil {
		return admin.ProbeResult{}, err
	}
	b, ok := ex.(*deepseek.Executor)
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("%w：账号 %s 没有余额查询", admin.ErrProbeUnsupported, a.ID)
	}
	cl, ok := g.accountClient(a)
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("%w：账号 %s 不可用", admin.ErrProbeUnsupported, a.ID)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	bal, cur, err := b.Balance(ctx, a.View(), cl, q)
	if err != nil {
		g.log.Info("查询余额失败", "account", a.ID, "err", err)
		return admin.ProbeResult{Error: err.Error()}, nil
	}
	// 直接写库（不经 recorder 排队）：网页查完马上重读账号列表
	if err := g.Store.SaveCredits(ctx, []store.Credits{{Account: a.ID, Balance: bal, HasBalance: true, Currency: cur, BalanceAt: g.now()}}); err != nil {
		return admin.ProbeResult{}, err
	}
	g.log.Info("查询余额", "account", a.ID)
	return admin.ProbeResult{Balance: &bal, Currency: cur}, nil
}
