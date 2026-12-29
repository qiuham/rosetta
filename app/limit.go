package app

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"rosetta/account"
	"rosetta/core"
	"rosetta/sdk/convert"
)

// 每个号的并发上限（limits.max_concurrency，号自己的 max_concurrency 盖过它；0 表示不限）。只在业务层做，核心不动：
//
//  1. 名额在核心取凭据时占（limitedCreds.Get）。核心每次尝试都先取这次挑到的号的凭据，所以“取凭据”就是“这个请求要在
//     这个号上发了”。一个请求同一时刻最多占一个号的名额：换到下一个号时放掉上一个；请求结束（fresh 包的处理函数返回，
//     流也写完了）时放掉。
//  2. 号满了：当前路由还有别的号有空，就对核心说“这个号暂时拿不到凭据”（core.CredError，Kind Later，不写摘除时刻），
//     核心只在这个请求里排除它、换号，不冷却它。当前路由的号都满了，就在挑到的号上等，最多 limits.max_concurrency_wait，
//     等不到回 429。照 sub2api：满了换号（粘性的号也换，不单独排队，plan-features.md 6.7），都满了排队 30 秒
//     （fallback_wait_timeout，internal/config/config.go 2608-2611），超时回 429（handler/gateway_handler.go 428-436）。
//  3. 名额按“号 + 世代”记，只在本进程里：换进程时新旧两个工作进程各数各的（设计稿 5.8），最多短时到两倍。
//  4. 不经过 fresh 的请求（管理网页手动的额度探测）不占名额。
//
// 局限（业务层做不到的）：核心挑号时不知道号满了，满的号仍会被挑中、再换掉；这种没发出去的尝试不占 limits.max_attempts
// （core failure.noAttempt），只在这个请求里换号。

// errBusy 是号的并发满了（只进日志）。
var errBusy = errors.New("这个号的并发满了")

// slotKey 是一个号的一个世代（同核心的节点 + 世代）。
type slotKey struct {
	id  string
	gen uint64
}

// limiter 数每个号正在用的名额。
type limiter struct {
	mu      sync.Mutex
	active  map[slotKey]int
	changed chan struct{} // 有名额放掉时关掉、换新的：等名额的人醒来再看一次
}

func newLimiter() *limiter {
	return &limiter{active: map[slotKey]int{}, changed: make(chan struct{})}
}

// tryTake 没满就占一个名额，返回 true；满了返回 false 和“有名额放掉”时会关掉的通道。limit 为 0 不限，不记数。
func (l *limiter) tryTake(k slotKey, limit int) (bool, <-chan struct{}) {
	if limit <= 0 {
		return true, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[k] < limit {
		l.active[k]++
		return true, nil
	}
	return false, l.changed
}

func (l *limiter) release(k slotKey) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[k] <= 1 {
		delete(l.active, k)
	} else {
		l.active[k]--
	}
	close(l.changed)
	l.changed = make(chan struct{})
}

func (l *limiter) inUse(k slotKey) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active[k]
}

// slotHolder 是一个请求占着的名额（放在请求的 context 里，fresh 放进去）。一个请求的尝试一个接一个，不并发；
// 管理接口的额度探测（核心的 Send）在同一个请求里、同一个号上发，不另占。
type slotHolder struct {
	mu        sync.Mutex
	key       slotKey
	held      bool      // 占着 key 的一个名额（不限的号不占）
	on        bool      // 正在 key 上（不限的号也算）
	waitUntil time.Time // 全满时这一次请求最多等到何时；换了号也不重新计时
}

type slotHolderKey struct{}

func withSlotHolder(ctx context.Context) (context.Context, *slotHolder) {
	h := &slotHolder{}
	return context.WithValue(ctx, slotHolderKey{}, h), h
}

// done 是请求结束：放掉占着的名额。
func (h *slotHolder) done(l *limiter) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held {
		l.release(h.key)
	}
	h.held, h.on = false, false
}

// maxConcurrency 是号 a 的并发上限：号自己写了用号的，否则用配置的；0 不限。
func (g *Gateway) maxConcurrency(a account.Account) int {
	if a.MaxConcurrency > 0 {
		return a.MaxConcurrency
	}
	return g.Loader.Current().Limits.MaxConcurrency
}

// take 在号 node 上占一个名额（见文件开头）。占不到时返回 *core.CredError（核心换号或回 429）。
func (g *Gateway) take(ctx context.Context, node string, gen uint64) error {
	h, _ := ctx.Value(slotHolderKey{}).(*slotHolder)
	if h == nil {
		return nil
	}
	k := slotKey{node, gen}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.on && h.key == k {
		return nil
	}
	if h.held {
		g.slots.release(h.key)
	}
	h.held, h.on = false, false
	acct, _, _, ok := g.lookup(node)
	if !ok {
		return nil // 不在当前快照里的号：取凭据那一步会报
	}
	limit := g.maxConcurrency(acct)
	var wait <-chan struct{}
	if ok, wait = g.slots.tryTake(k, limit); ok {
		h.key, h.held, h.on = k, limit > 0, true
		return nil
	}
	if g.othersFree(ctx, acct) {
		return busy(nil)
	}
	now := g.now()
	if h.waitUntil.IsZero() {
		h.waitUntil = now.Add(g.Loader.Current().Limits.MaxConcurrencyWait)
	}
	remaining := h.waitUntil.Sub(now)
	if remaining <= 0 {
		return busy(errors.New("当前路由的号都满了，等到上限"))
	}
	timer := time.NewTimer(remaining)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return busy(errors.New("当前路由的号都满了，等到上限"))
		case <-wait:
		}
		if ok, wait = g.slots.tryTake(k, limit); ok {
			h.key, h.held, h.on = k, true, true
			return nil
		}
		if g.othersFree(ctx, acct) {
			return busy(nil)
		}
	}
}

// busy 是号满了给核心的结果：不写摘除时刻（核心不冷却这个号，只在这个请求里换号）；号都试过了，核心回这个错误。
func busy(err error) *core.CredError {
	if err == nil {
		err = errBusy
	}
	return &core.CredError{Kind: core.Later, Err: err, SignalKind: convert.KindCapacity, Reason: "concurrency",
		Failure: core.Failure{Status: http.StatusTooManyRequests, Code: core.CodeRateLimit, Message: "账号都忙（并发满了），稍后再试"}}
}

// othersFree 报告当前路由能接这次请求的其他号里，有没有还有并发空位的（不在冷却、没到上限、接这次的模型，
// 并且是当前路由规则允许的节点）。不按平台过滤：同一个模型可以由多个平台/provider 的号提供。核心把路由键和路由放进了 ctx
// （core.RouteKeyFrom、core.Server.Remaining）；没有路由键时（单测、手发）不按模型过滤。
func (g *Gateway) othersFree(ctx context.Context, self account.Account) bool {
	if core.PinnedFrom(ctx) {
		return false
	}
	cooling := map[slotKey]bool{}
	now := g.now()
	model := core.RouteKeyFrom(ctx)
	for _, c := range g.Pool.Active() {
		if c.Until.After(now) && (c.Model == "" || c.Model == model) {
			cooling[slotKey{c.Account, c.Gen}] = true
		}
	}
	blocked := func(id string, gen uint64) bool {
		return id == self.ID || cooling[slotKey{id, gen}] || cooling[slotKey{id, 0}]
	}
	if candidates, ok := g.Core.Remaining(ctx); ok {
		m := g.nodes.Load()
		if m == nil {
			return false
		}
		for _, c := range candidates {
			if c.Skip == core.SkipNeed { // 该阶段还有不需要并发名额的本地备选
				return true
			}
			if blocked(c.Node, c.Gen) {
				continue
			}
			if n, ok := (*m)[c.Node]; ok && n.acct.Gen == c.Gen {
				if limit := g.maxConcurrency(n.acct); limit <= 0 || g.slots.inUse(slotKey{c.Node, c.Gen}) < limit {
					return true
				}
			}
		}
		return false
	}
	for _, a := range g.roster(ctx).Accounts() {
		if a.Paused || blocked(a.ID, a.Gen) {
			continue
		}
		if limit := g.maxConcurrency(a); limit <= 0 || g.slots.inUse(slotKey{a.ID, a.Gen}) < limit {
			return true
		}
	}
	return false
}

// limitedCreds 是交给核心的凭据：先占并发名额，再取凭据。
type limitedCreds struct {
	core.Credentials
	g *Gateway
}

// Get 见 core.Credentials。
func (c limitedCreds) Get(ctx context.Context, node string, gen uint64) (core.Credential, error) {
	if err := c.g.take(ctx, node, gen); err != nil {
		return core.Credential{}, err
	}
	return c.Credentials.Get(ctx, node, gen)
}
