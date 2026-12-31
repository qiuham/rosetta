package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"rosetta/account"
	"rosetta/admin"

	"rosetta/core"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
)

// 手动额度探测（11-24 用户定：手动，不自动发）。交互式 Claude Code 只在启动时发一个额度探测（max_tokens 1，问 "quota"；
// 源码 qt()，样本 tui-unset/two-turn/009），回复头里有这个号 5 小时、7 天两个窗口的用量。用户的客户端平时一直开着，
// 网关按会话自动发反而比官方多，所以只在管理员要时发：POST /api/accounts/{id}/probe。
//
// 应用层造一个中间格式的额度探测，带类别 llm.ClassQuotaProbe，用 core.Server.Send 在这个号上走和普通请求同一条转换器、
// 核心发出去（报文由 anthropic-sub 照官方组装：模型 quota_model，beta quota_betas，头照交互式 Claude Code）。回复不给
// 任何客户端；回复头的用量由转换器交成计量，reporter.Meter 记进这个号的用量，也回给管理员。上游的错误按转换器的信号处理
// 这个号（例：429 用量满了摘除），和普通请求一样。客户端自己发来的额度探测照旧按类别组装转发。
//
// sub2api、CPA 没有类似的做法（11-24 查过）：sub2api 另调 GET /api/oauth/usage 取用量（account_usage_service.go 第 1625 行
// fetchOAuthUsageRaw，管理端触发）；CPA 只从普通回复的 anthropic-ratelimit-unified-* 头里读（sdk/cliproxy/auth/quota_signals.go）。

// 每个号最近一次额度探测的时刻（11-24 用户定）：管理员手动发的、客户端自己发来的（类别 quota_probe 的请求，reporter.Record）
// 都算，上游回了就记（不论状态码）。只在内存里：换进程不迁移（同会话状态），新进程里没有记录（LastProbe 返回 false）。
// 给以后“号 X 小时内没探测过，下一次对话前补一次”的规则用（另做）。

// probeTimes 是号 → 最近一次额度探测的时刻。
type probeTimes struct {
	mu sync.Mutex
	at map[string]time.Time
}

// probed 记下号 id 在 at 时刻探测过（比已记的晚才更新）。
func (g *Gateway) probed(id string, at time.Time) {
	g.probes.mu.Lock()
	defer g.probes.mu.Unlock()
	if g.probes.at == nil {
		g.probes.at = map[string]time.Time{}
	}
	if at.After(g.probes.at[id]) {
		g.probes.at[id] = at
	}
}

// renameProbe 把号 from 最近一次探测的时刻挪到 to（账号改名后网关调用）。
func (g *Gateway) renameProbe(from, to string) {
	g.probes.mu.Lock()
	defer g.probes.mu.Unlock()
	if at, ok := g.probes.at[from]; ok {
		delete(g.probes.at, from)
		if prev, exists := g.probes.at[to]; !exists || at.After(prev) {
			g.probes.at[to] = at
		}
	}
}

// LastProbe 是号 id 最近一次额度探测的时刻；这个进程里没探测过时返回 false。
func (g *Gateway) LastProbe(id string) (time.Time, bool) {
	g.probes.mu.Lock()
	defer g.probes.mu.Unlock()
	at, ok := g.probes.at[id]
	return at, ok
}

// 手动查额度（号卡片的“查询额度”）。每家只发官方客户端自己会发的请求（v2-quota，11-26；v3-credits 11-27 加了重置卡）：
//   - Claude 订阅号：Claude Code 2.1.358 的 GET /api/oauth/usage?cedar_ember=1&skip_spend=1（类别 quota_query，conv/anthropic
//     credits.go），额度窗口和重置卡都在回复里。以前发上面的额度探测（quota_probe）；换成它：一个请求拿到窗口和卡，不占对话额度
//     （v3-credits 评估，报告里写了理由）。额度探测只留给对话前自动补发（beforeAttempt）。
//   - Codex（OpenAI 登录号）：交互式 Codex 0.180.0 启动时发的 GET /backend-api/wham/rate-limit-reset-credits（类别 card_query，
//     重置卡）、GET /backend-api/wham/usage（类别 quota_query，窗口，conv/codex quota.go）；
//   - Antigravity（Google 登录号）：agy 1.5.16 启动时发的 POST /v1internal:loadCodeAssist（类别 plan_query，认套餐，
//     conv/antigravity plan.go）、POST /v1internal:retrieveUserQuotaSummary（类别 quota_query，conv/antigravity quota.go）。
//
// 订阅号的“点数”（Codex 的 credits 余额、Antigravity 的 AI 点数）用户 11-27 定不要了，不读不存。
//
// 请求都由号的转换器照官方组装，走核心（core.Server.Send），按上面的先后各发一次；回复里的额度窗口、卡、余额交成计量
// （llm.Quotas、llm.Cards），reporter.Meter 记进数据库。查卡失败不算查额度失败（写在 cards_error 里）。
// API key 号有余额接口的查账户余额（balance.go）；别的号没有查额度的请求，回 admin.ErrProbeUnsupported。
//
// 套餐（v4-plans）：Codex 的套餐在 wham/usage 的回复里顺路读（conv/codex plan.go）；Antigravity 的在 loadCodeAssist 的回复里；
// Claude 订阅号的先发 Claude Code 启动时也发的 GET /api/oauth/profile（类别 plan_query，conv/anthropic plan.go）。
// 查套餐失败不算查额度失败，只记日志。

// probeTimeout 是一次管理员额度探测最多等多久。
const probeTimeout = time.Minute

// autoProbeTimeout 是自动补发额度探测最多等多久。超时后放行本次对话。
const autoProbeTimeout = 10 * time.Second

// Probe 在号 id 上查一次额度（见上）。号不在当前快照里、没有查额度的请求时返回 admin.ErrProbeUnsupported。
func (g *Gateway) Probe(ctx context.Context, id string) (admin.ProbeResult, error) {
	var info nodeInfo
	ok := false
	if m := g.nodes.Load(); m != nil {
		info, ok = (*m)[id]
	}
	if !ok {
		return admin.ProbeResult{}, fmt.Errorf("%w：账号 %s 不可用", admin.ErrProbeUnsupported, id)
	}
	var classes []string
	if e, err := converterOf(info.acct); err == nil {
		classes = e.Probe
	}
	if len(classes) == 0 {
		if info.acct.Billing == account.BillingSubscription {
			if p := platforms[info.acct.Platform]; p != nil && p.Quota != nil {
				return g.probeQuota(ctx, id) // 订阅 API key 号查套餐额度（quota.go）
			}
		}
		return g.queryBalance(ctx, info.acct) // 按量 API key 号查账户余额（balance.go）；没有余额接口时不支持
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	var res admin.ProbeResult
	var err error
	for _, class := range classes {
		if class == llm.ClassPlanQuery {
			if pr, perr := g.query(ctx, id, class); perr != nil && !errors.Is(perr, core.ErrNoNode) {
				g.log.Info("查套餐失败", "account", id, "status", pr.Status, "err", perr)
			}
			continue
		}
		if class == llm.ClassCardQuery {
			if cr, cerr := g.query(ctx, id, class); cerr != nil && !errors.Is(cerr, core.ErrNoNode) {
				res.CardsError = cr.Error
				g.log.Info("查重置卡失败", "account", id, "status", cr.Status, "err", cerr)
			}
			continue
		}
		credits := res.CardsError
		res, err = g.query(ctx, id, class)
		res.CardsError = credits
	}
	if errors.Is(err, core.ErrNoNode) {
		return admin.ProbeResult{}, fmt.Errorf("%w：账号 %s 不可用", admin.ErrProbeUnsupported, id)
	}
	out := res
	if at, ok := g.LastProbe(id); ok {
		s := at.UTC().Format(time.RFC3339)
		out.LastProbeAt = &s
	}
	if err != nil {
		out.Error = err.Error() // 上游的错误照样回给管理员（状态码、原因），不算接口失败
		g.log.Info("额度探测失败", "account", id, "status", res.Status, "err", err)
		return out, nil
	}
	g.log.Info("额度探测", "account", id, "status", res.Status)
	return out, nil
}

// probeLock 串行化同一个号的自动探测。不同号互不等待。
// 等待也受 ctx 限制；超过 10 秒时，本次对话直接放行。
func (g *Gateway) probeLock(ctx context.Context, id string) (func(), bool) {
	v, _ := g.probeMu.LoadOrStore(id, make(chan struct{}, 1))
	ch := v.(chan struct{})
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, true
	case <-ctx.Done():
		return nil, false
	}
}

// beforeAttempt 在对话真正发出前补额度探测。探测失败只记时刻，本次对话继续。
func (g *Gateway) beforeAttempt(ctx context.Context, a *core.Attempt) {
	if a.Class != llm.ClassMain || a.Op != "" {
		return
	}
	o, ok := a.Opts.(llm.AutoProbe)
	if !ok || o.AutoProbeInterval() <= 0 {
		return
	}
	last, seen := g.LastProbe(a.Node)
	if seen && g.now().Sub(last) < o.AutoProbeInterval() {
		return
	}
	pctx, cancel := context.WithTimeout(ctx, autoProbeTimeout)
	defer cancel()
	unlock, ok := g.probeLock(pctx, a.Node)
	if !ok {
		return
	}
	defer unlock()
	last, seen = g.LastProbe(a.Node)
	if seen && g.now().Sub(last) < o.AutoProbeInterval() {
		return
	}
	_, err := g.probe(pctx, a.Node)
	if err != nil {
		g.log.Warn("自动额度探测失败，本次对话继续", "account", a.Node, "err", err)
	}
}

// probe 发一次额度探测。它和管理员接口共用同一条路径。
func (g *Gateway) probe(ctx context.Context, id string) (admin.ProbeResult, error) {
	sent := g.now()
	res, err := g.Core.Send(ctx, core.Side[ir.Request, ir.Event]{Node: id, Mid: quotaProbe(), Class: llm.ClassQuotaProbe,
		Caller: core.Caller{Name: "auto"}})
	g.probed(id, sent)
	out := admin.ProbeResult{Status: res.Status, Usage: probeUsage(res.Meter)}
	if err != nil {
		out.Error = err.Error()
		return out, err
	}
	return out, nil
}

// query 发一次查额度（类别 quota_query）或查卡（card_query）、查套餐（plan_query）的请求：中间格式是空的，转换器照官方组装。
func (g *Gateway) query(ctx context.Context, id, class string) (admin.ProbeResult, error) {
	res, err := g.Core.Send(ctx, core.Side[ir.Request, ir.Event]{Node: id, Mid: &ir.Request{}, Class: class,
		Caller: core.Caller{Name: "admin"}})
	out := admin.ProbeResult{Status: res.Status, Usage: probeUsage(res.Meter)}
	if err != nil {
		out.Error = err.Error()
	}
	return out, err
}

// quotaProbe 是额度探测的中间格式：一条用户消息 "quota"，max_tokens 1（模型由转换器换成 quota_model）。
func quotaProbe() *ir.Request {
	return &ir.Request{MaxTokens: 1, Messages: []ir.Message{{Role: ir.RoleUser, Blocks: []ir.Block{{Kind: ir.KindText, Text: ir.S("quota")}}}}}
}

// probeUsage 把计量里的额度窗口（llm.Quotas）写成管理接口的用量：管哪些模型、窗口长度、已用百分比、重置时刻。
func probeUsage(ms []core.Meter) []admin.ProbeWindow {
	var out []admin.ProbeWindow
	for _, q := range llm.Quotas(ms) {
		pw := admin.ProbeWindow{Scope: q.Scope, Minutes: q.Minutes, WindowKind: llm.QuotaWindowKind(q.Minutes), UsedPercent: q.UsedPercent}
		if q.ResetAt > 0 {
			t := time.Unix(q.ResetAt, 0).UTC().Format(time.RFC3339)
			pw.ResetAt = &t
		}
		out = append(out, pw)
	}
	return out
}
