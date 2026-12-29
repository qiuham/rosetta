package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"rosetta/core"
	"rosetta/pool"
	"rosetta/sdk/convert"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/ir"
	"rosetta/store"
)

// ---- 调用方 ----

type callers struct{ g *Gateway }

// Lookup 按入口 e 的密钥位置（客户端设置的 key_from）读密钥、找 key；转给上游前去掉放密钥的请求头。
func (c callers) Lookup(r *http.Request, e *core.Entry) (core.Caller, *core.Failure) {
	key, strip := keyOf(r, clientCommon(e.Opts))
	k, msg, ok := authorized(c.g.roster(r.Context()), key)
	if !ok {
		return core.Caller{}, &core.Failure{Status: http.StatusUnauthorized, Code: core.CodeAuth, Message: msg}
	}
	return core.Caller{Name: k.Name, User: k.User, Strip: strip, Harness: e.Client}, nil
}

// ---- 摘除、计量、记录、日志 ----

type reporter struct {
	g   *Gateway
	log *slog.Logger
}

// Eject 把摘除写进冷却记录（数据库里，别的工作进程 1 秒内看到）。原因记成以前冷却记录的原因，规则名记信号的原因。
func (r reporter) Eject(node string, gen uint64, until time.Time, reason string) {
	r.EjectScoped(node, gen, core.EjectInfo{Until: until, Reason: reason})
}

// EjectScoped 同 Eject，支持按路由键（模型）冷却、通用语义和指数退避。冷却和停用只对世代 gen 的号生效：
// 请求发出以后号删了又加，旧号的失败不算到同名的新号上（写库时校验）。
func (r reporter) EjectScoped(node string, gen uint64, e core.EjectInfo) {
	c := pool.Cooldown{Account: node, Gen: gen, Model: e.Key, Until: e.Until, Reason: coolReason(e.Kind, e.Reason), Rule: e.Reason}
	if e.BackoffBase > 0 {
		r.g.Pool.CoolBackoff(c, e.BackoffBase, e.BackoffMax)
	} else {
		r.g.Pool.Cool(c)
	}
	if convert.Kind(e.Kind) == convert.KindDisabled {
		go r.g.disable(node, gen, e.Reason) // Reporter 不能阻塞：写库在后台
	}
}

// disable 是上游说号被停用（封号，信号预设 disable）：数据库里把号停用、写原因（例“disable: TOS_VIOLATION”）。
// 修订号加一，下一个请求重拼快照时号就不在里面了：不再被挑中，后台的模型清单同步、额度探测、刷新都只走启用的号，一起跳过。
// 冷却（core.MaxEject）由 Eject 记了；人工确认后 rosetta account set --enabled true 或管理接口启用，冷却一起撤。
func (g *Gateway) disable(id string, gen uint64, reason string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := g.Store.DisableAccount(ctx, id, gen, reason)
	if errors.Is(err, store.ErrNotFound) {
		g.log.Info("上游说号被停用，但这个号已删或已重建，不处理", "account", id, "gen", gen, "reason", reason)
		return
	}
	if err != nil {
		g.log.Error("上游说号被停用，没能写进数据库", "account", id, "reason", reason, "err", err)
		return
	}
	g.log.Error("上游说号被停用，已停用这个号，要人工处理", "account", id, "reason", reason)
}

// coolReason 把信号的通用语义换成冷却记录的原因。转换器必须给 Kind，不再看 Reason 字符串猜厂商/规则名。
func coolReason(kind, _ string) pool.Reason {
	switch convert.Kind(kind) {
	case convert.KindQuota:
		return pool.ReasonWindowExhausted
	case convert.KindAuth:
		return pool.ReasonAuth
	case convert.KindDisabled:
		return pool.ReasonDisabled
	case convert.KindModelMissing:
		return pool.ReasonModelMissing
	case convert.KindCapacity, convert.KindTransport, convert.KindProtocol:
		return pool.ReasonCapacity
	default:
		return pool.ReasonRateLimited
	}
}

// Meter 把转换器交的额度窗口（llm.Quotas：Codex、Claude 订阅号的回复头，Antigravity、Codex 的查额度回复）记进数据库，
// 重置卡（llm.Cards：查额度、查卡的回复）也是（credits.go），订阅套餐（llm.PlanOf）也是。
//
// 用量、卡和套餐带世代 gen：旧号的回复不记到同名的新号上。
func (r reporter) Meter(node string, gen uint64, ms []core.Meter) {
	now := time.Now()
	r.g.recorder.RecordUsage(usageRows(node, gen, now, llm.Quotas(ms)))
	if c, ok := r.g.creditsRow(node, now, ms); ok {
		c.Gen = gen
		r.g.recorder.RecordCredits(c)
	}
	if name, ok := llm.PlanOf(ms); ok { // 订阅套餐（v4-plans）：查额度、查套餐的回复里平台认出的
		r.g.recorder.RecordPlan(store.Plan{Account: node, Gen: gen, Name: name, SeenAt: now})
	}
}

// usageRows 把一个号的额度窗口写成数据库的行，seen 是看到的时刻。
func usageRows(node string, gen uint64, seen time.Time, qs []llm.QuotaWindow) []store.Usage {
	var us []store.Usage
	for _, q := range qs {
		u := store.Usage{Account: node, Gen: gen, SeenAt: seen, UsageWindow: store.UsageWindow{Scope: q.Scope, Minutes: q.Minutes, UsedPercent: q.UsedPercent}}
		if q.ResetAt > 0 {
			u.ResetAt = time.Unix(q.ResetAt, 0)
		}
		us = append(us, u)
	}
	return us
}

// Record 记一行日志，写一条请求记录（以前 pipeline 的 call.done）。模型名记换名以后的。
func (r reporter) Record(rec core.Record) {
	if rec.Outcome == core.Completed && rec.Node != "" {
		r.g.Pool.ResetLevel(rec.Node, rec.Gen, rec.RouteKey)
	}
	if rec.Class == llm.ClassQuotaProbe && rec.Node != "" && rec.Status != 0 {
		r.g.probed(rec.Node, rec.Start) // 客户端自己发来的额度探测也算
	}
	model := rec.Model
	if model == "" {
		model = rec.RouteKey
	}
	platform := ""
	if m := r.g.nodes.Load(); m != nil && rec.Node != "" {
		if n, ok := (*m)[rec.Node]; ok && n.acct.Gen == rec.Gen {
			platform = n.acct.Platform
			r.g.warnUnlisted(rec.RequestID, n, model)
		}
	}
	ms := rec.Duration.Milliseconds()
	if rec.Outcome == core.Disconnected {
		r.log.Info("请求结束：客户端断开", "req", rec.RequestID, "key", rec.Caller.Name, "model", model, "account", rec.Node, "attempts", rec.Attempts, "ms", ms)
	} else {
		r.log.Info("请求结束", "req", rec.RequestID, "key", rec.Caller.Name, "model", model, "account", rec.Node, "attempts", rec.Attempts,
			"status", rec.Status, "outcome", int(rec.Outcome), "ms", ms, "transport", rec.Transport, "upstream_transport", rec.UpstreamTransport, "fail", rec.Fail)
	}
	if rec.Caller.Name != "" {
		r.g.recorder.Record(store.RequestRecord{At: rec.Start, RequestID: rec.RequestID, Key: rec.Caller.Name, User: rec.Caller.User, Harness: rec.Caller.Harness,
			Model: model, Platform: platform, Account: rec.Node, Attempts: rec.Attempts, Status: rec.Status,
			StreamFailed: rec.Outcome == core.Truncated || rec.Outcome == core.StreamFailed, Millis: ms, Tokens: tokensOf(rec.Meters),
			Transport: rec.Transport, UpstreamTransport: rec.UpstreamTransport, Fail: rec.Fail, Events: rec.Events, FirstTokenMS: rec.FirstTokenMS})
	}
}

// tokensOf 从请求的计量里取 4 个 token 数（计量名见 ir.MeterInput 等）。一个都没有时返回 nil（拿不到用量，记空）。
func tokensOf(ms []core.Meter) *store.Tokens {
	var t store.Tokens
	found := false
	for _, m := range ms {
		var p *int64
		switch m.Name {
		case ir.MeterInput:
			p = &t.Input
		case ir.MeterCacheRead:
			p = &t.CacheRead
		case ir.MeterCacheWrite:
			p = &t.CacheWrite
		case ir.MeterOutput:
			p = &t.Output
		default:
			continue
		}
		*p, found = m.Value, true
	}
	if !found {
		return nil
	}
	return &t
}

func (r reporter) Log(level int, msg string, kv ...any) {
	r.log.Log(context.Background(), slog.Level(level), msg, kv...)
}

// ---- 错误文字（照以前 pipeline 的写法） ----

type explainer struct{ g *Gateway }

func (e explainer) Explain(kind string, f core.Failure, x core.ExplainInfo) core.Failure {
	switch kind {
	case core.ExplainNoRoute:
		f.Message = e.g.noRoute(x.RouteKey)
	case core.ExplainNoNode:
		f.Message = e.g.noRoute(x.RouteKey)
	case core.ExplainAllEjected:
		f.Message = fmt.Sprintf("账号都在冷却，最早 %s（北京时间）恢复，约 %s后", x.Until.In(beijing).Format("2006-01-02 15:04"), roughly(x.Until.Sub(x.Now)))
	case core.ExplainNoAvailable:
		f.Message = "接模型 " + x.RouteKey + " 的号都不可用"
	case core.ExplainNetwork:
		f.Message = fmt.Sprintf("连不上上游（详情看 rosetta 日志，请求编号 %s）", x.RequestID)
	case core.ExplainCredential:
		f.Message = fmt.Sprintf("上游账号的令牌不可用，要重新登录或人工处理（详情看 rosetta 日志，请求编号 %s）", x.RequestID)
		if x.Cred == core.Later {
			f.Message = fmt.Sprintf("上游账号的凭据读不了（详情看 rosetta 日志，请求编号 %s）", x.RequestID)
		}
	}
	return f
}

// noRoute 写“没有号接这个模型”的错误文字。没写模型白名单、清单还没拉到的号要点名（它们拉到清单后可能就接了）。
// 例子：没有号接模型 gpt-6.1-sol；号 cx03 的模型清单还没拉到（新号会自动拉；也能执行 rosetta sync <配置目录>）。
func (g *Gateway) noRoute(model string) string {
	msg := "没有号接模型 " + model
	m := g.nodes.Load()
	if m == nil {
		return msg
	}
	var pending []string
	for id, n := range *m {
		c, ok := n.node.Opts.(interface{ CommonOptions() *llm.Common })
		if !ok || len(c.CommonOptions().Models) > 0 {
			continue
		}
		if _, at := g.Catalog.AccountModels(n.acct); at.IsZero() {
			pending = append(pending, id)
		}
	}
	if len(pending) > 0 {
		sort.Strings(pending)
		msg += "；号 " + strings.Join(pending, "、") + " 的模型清单还没拉到（新号会自动拉；也能执行 rosetta sync <配置目录>）"
	}
	return msg
}

// authorized 找密钥 key（读法见 keyOf），用户要启用。不通过时 msg 说原因：key 不对，或 key 的用户已停用。
func authorized(r *store.Roster, key string) (store.Key, string, bool) {
	k, ok := r.KeyBySHA256(sha256.Sum256([]byte(key)))
	switch {
	case !ok:
		return k, "key 不对", false
	case !r.UserEnabled(k.User):
		return k, "用户 " + k.User + " 已停用", false
	}
	return k, "", true
}

// defaultKey 是网关自己的地址（状态、同步）读的密钥：X-Api-Key，或 Authorization: Bearer。
func defaultKey(r *http.Request) string {
	key, _ := keyOf(r, nil)
	return key
}

var beijing = time.FixedZone("北京时间", 8*3600)

// roughly 把时长写成大约的中文：7 天 23 小时、3 小时 5 分钟、12 分钟、40 秒。
func roughly(d time.Duration) string {
	d = max(d, 0).Round(time.Second)
	days, hours, mins := int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour), int(d%time.Hour/time.Minute)
	switch {
	case days > 0:
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	case hours > 0:
		return fmt.Sprintf("%d 小时 %d 分钟", hours, mins)
	case mins > 0:
		return fmt.Sprintf("%d 分钟", mins)
	}
	return fmt.Sprintf("%d 秒", int(d/time.Second))
}

// warnUnlisted：号写了模型白名单、它的模型清单已经拉到、而清单里没有这个模型（换名以后的）时，照常发，写一条 Warn（同以前）。
func (g *Gateway) warnUnlisted(req string, n nodeInfo, model string) {
	c, ok := n.node.Opts.(interface{ CommonOptions() *llm.Common })
	if !ok || len(c.CommonOptions().Models) == 0 || model == "" {
		return
	}
	if ms, at := g.Catalog.AccountModels(n.acct); !at.IsZero() && !slices.Contains(ms, model) {
		g.log.Warn("模型不在号的模型清单里，照常发", "req", req, "model", model, "account", n.acct.ID)
	}
}
