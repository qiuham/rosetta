package core

import (
	"context"
	"net/http"
	"strings"
	"time"

	"rosetta/sdk/plugin"
)

// call 是一个请求从头到尾的状态。只在处理它的协程里用。
type call[M, E any] struct {
	s      *Server[M, E]
	client Client[M, E]
	path   string
	ctx    context.Context
	id     string
	start  time.Time
	snap   *compiled

	caller Caller
	req    *Req
	ins    Inspect
	route  Route
	pool   *poolState
	mid    *M // 中间值：要转换时解一次，之后复用

	out  *out
	w    ClientWriter[E] // 当前尝试的写者；没提交时每次尝试新建
	slot *slot           // 转换器看门狗的格子；看门狗没开时为 nil

	lazyIn     Input[M] // 懒解析输入：整个请求共享，Decode 结果和错误只算一次
	inputReady bool

	exclude       map[nodeKey]bool
	sameCount     map[string]int // RetrySame 按 Reason 数
	fallbackAllow bool           // RetrySame 耗尽改走 Exhausted 时允许这一回合超出 MaxAttempts
	fallbackUsed  bool           // Exhausted 是否已经用过（只一次）
	keepBinding   bool           // 这次请求里绑定的节点临时失败（5xx 等），成功换到别的号也不改绑
	waited        bool           // 全冷却时已经等过一次
	skey          string         // 当前尝试的会话键（Exhausted 带 Session 时写入）
	last          *failure       // 最近一次失败
	lastReal      *failure       // 最近一次真实的上游错误
	attempts      int
	node          *Node // 最后一次尝试的节点
	marks         []string
	markConv      string      // marks 是哪个转换器给的
	cred          *Credential // RetrySame 刷新后拿到的新凭据，下一次尝试用
	sentVersion   uint64      // 最后一次尝试实际发出去的凭据版本（401 刷新按它去重）
	model         string      // 最后一次尝试实际发给上游的模型名（OutRequest.Model；记录用）
	meters        []Meter     // PerRequest 的计量；一开始指向 meterBuf，不多分配
	meterBuf      [4]Meter    // 例：转换器交出的 4 个 token 数
	session       []byte      // 这次尝试里读者最后给的 Step.Session
	keep          *heldWS     // 这次尝试成功后要留下的连接（OutRequest.Keep）
	outcome       Outcome
	transport     string   // 这次尝试怎么连的上游（Record.UpstreamTransport）；每次尝试开始时清空
	reused        bool     // 这次尝试用的是留着的 WebSocket 连接（没新握手）
	events        []string // 这次尝试收到的消息种类（eventType），最多 maxEvents 条
	recorded      bool
	firstToken    time.Duration // 这次尝试里上游第一个语义内容块到达的时间（从请求开始算）
	firstTokenSet bool
	side          bool    // 业务包自己发的请求（side.go）：不读不改会话状态
	sideMeters    []Meter // Send 时回复头交出的计量（放进 SideResult）
}

// serve 处理请求：看请求 → 选路由 → 尝试循环。
func (c *call[M, E]) serve() {
	c.enter()
	ins, err := c.client.Inspect(c.req)
	c.leave()
	if err != nil {
		c.failNow(Failure{Status: http.StatusBadRequest, Code: CodeInvalidRequest, Message: err.Error()})
		return
	}
	c.ins = ins
	keys := []string{ins.RouteKey}
	if c.s.cfg.RouteKeys != nil {
		if ks := c.s.cfg.RouteKeys(c.caller, c.req, ins.RouteKey); len(ks) > 0 {
			keys = ks
		}
	}
	rt, key, ok := c.snap.matchKeys(c.path, keys, c.caller.Harness)
	if ok {
		c.ins.RouteKey = key
	}
	if !ok {
		f := c.s.explain(ExplainNoRoute, explainFailure(http.StatusBadRequest, CodeInvalidRequest, "没有路由接 "+ins.RouteKey),
			ExplainInfo{RequestID: c.id, RouteKey: ins.RouteKey})
		c.failNow(f)
		return
	}
	c.route, c.pool = rt, c.snap.pools[rt.Pool]
	c.ctx = context.WithValue(c.ctx, routeKeyKey{}, routeInfo{key: c.ins.RouteKey, harness: c.caller.Harness, route: c.route})
	c.s.budget.active.Add(1)
	defer c.s.budget.active.Add(-1)
	c.loop()
}

// writer 返回这次尝试用的写者：没提交时新建（丢掉上一次尝试攒的状态）。
func (c *call[M, E]) writer(fresh bool) ClientWriter[E] {
	if c.w == nil || (fresh && !c.out.committed()) {
		c.enter()
		c.w = c.client.Writer(c.ins)
		c.leave()
	}
	return c.w
}

// failNow 在尝试循环之前回错误（认不出调用方、请求体太大、解析失败、没有路由）。
func (c *call[M, E]) failNow(f Failure) {
	w := c.writer(true)
	c.enter()
	_ = w.Fail(c.out, f)
	c.leave()
	c.outcome = Failed
}

// loop 是尝试循环（设计稿 5.4 末尾“核心怎么执行信号”）。
func (c *call[M, E]) loop() {
	rp := c.pool.pool.Retry
	var same *Node
	for {
		if (c.attempts >= max(rp.MaxAttempts, 1) || (rp.MaxTotal > 0 && c.s.cfg.Now().Sub(c.start) > rp.MaxTotal)) && !c.fallbackAllow {
			c.giveUp(c.last)
			return
		}
		c.fallbackAllow = false
		n := same
		if n == nil {
			if n = c.pick(); n == nil {
				return
			}
		}
		c.attempts++
		c.node = n
		f := c.attempt(n)
		if f == nil {
			c.outcome = Completed
			c.bindAfterSuccess(n)
			return
		}
		if f.noAttempt {
			c.attempts--
		}
		next, done := c.handle(n, f)
		if done {
			return
		}
		same = next
	}
}

// bindingKey 是这条会话的粘性绑定键（调用方 + 粘性键）；没有粘性键、业务包的 Side 请求是空串。
func (c *call[M, E]) bindingKey() string {
	if c.side || c.ins.StickyKey == "" {
		return ""
	}
	return c.caller.Name + "\x00" + c.ins.StickyKey + "\x00" + c.ins.RouteKey
}

// bindAfterSuccess：成功后把这条会话绑到用的节点。绑定的节点这次只是因为 5xx 等临时问题换到别的号时，不改绑。
func (c *call[M, E]) bindAfterSuccess(n *Node) {
	key := c.bindingKey()
	if key == "" {
		return
	}
	now := c.s.cfg.Now()
	if cur := c.s.sessions.bound(key, now); cur == "" || cur == n.ID || !c.keepBinding {
		c.s.sessions.bindSticky(key, n.ID, now)
	}
}

// noteBindFailure：按失败信号的通用语义决定粘性绑定改不改。限流、额度、鉴权、模型缺失、停用要改绑；
// 5xx 等容量问题只是本次临时换号，绑定留着。
func (c *call[M, E]) noteBindFailure(n *Node, sig Signal) {
	key := c.bindingKey()
	if key == "" {
		return
	}
	now := c.s.cfg.Now()
	if c.s.sessions.bound(key, now) != n.ID {
		return
	}
	switch sig.Kind {
	case plugin.KindRateLimit, plugin.KindQuota, plugin.KindAuth, plugin.KindModelMissing, plugin.KindDisabled:
		c.s.sessions.unbindSticky(key)
	default:
		c.keepBinding = true
	}
}

// pick 挑节点；挑不到时回错误，返回 nil。所有候选都在冷却、最早恢复不超过 max_wait_total 且请求还有时间时，等一次再挑。
func (c *call[M, E]) pick() *Node {
	sticky := c.bindingKey()
	for {
		now := c.s.cfg.Now()
		preferred := ""
		if sticky != "" {
			preferred = c.s.sessions.bound(sticky, now)
		}
		r := c.s.picker.pickBound(c.pool, &c.route, c.ins.RouteKey, c.exclude, sticky, now, c.caller.Harness, preferred)
		if r.node != nil {
			return r.node
		}
		if r.why == ExplainAllEjected && !c.waited {
			if d, ok := c.waitCooled(r.earliest, now); ok {
				c.waited = true
				c.s.log(LevelInfo, "候选都在冷却，等最早恢复后重试", "req", c.id, "pool", c.pool.pool.Name, "until", r.earliest, "wait", d)
				if !sleep(c.ctx, d) {
					c.outcome = Disconnected
					return nil
				}
				continue
			}
		}
		x := ExplainInfo{RequestID: c.id, Pool: c.pool.pool.Name, RouteKey: c.ins.RouteKey, Until: r.earliest}
		switch {
		case r.why == ExplainNoNode && c.route.Restrict:
			c.giveUp(&failure{f: c.s.explain(ExplainNoNode,
				explainFailure(http.StatusBadRequest, CodeInvalidRequest, "没有号接模型 "+c.ins.RouteKey), x)})
		case r.why == ExplainNoNode:
			c.giveUp(&failure{f: c.s.explain(ExplainNoNode,
				explainFailure(http.StatusServiceUnavailable, CodeAPI, "池 "+c.pool.pool.Name+" 没有节点"), x)})
		case r.why == ExplainAllEjected && c.lastReal == nil:
			c.giveUp(&failure{f: c.s.explain(ExplainAllEjected,
				explainFailure(http.StatusTooManyRequests, CodeRateLimit, "节点都在摘除，最早 "+r.earliest.Format(time.RFC3339)+" 恢复"), x)})
		default:
			c.giveUp(c.last)
		}
		return nil
	}
}

// waitCooled 算全冷却时这次要等多久：最早恢复在 max_wait_total 以内，且不超过 MaxTotal 剩下的时间。
func (c *call[M, E]) waitCooled(earliest, now time.Time) (time.Duration, bool) {
	rp := c.pool.pool.Retry
	if rp.MaxWaitTotal <= 0 || !earliest.After(now) {
		return 0, false
	}
	d := earliest.Sub(now)
	if d > rp.MaxWaitTotal {
		return 0, false
	}
	if rp.MaxTotal > 0 && now.Sub(c.start)+d > rp.MaxTotal {
		return 0, false
	}
	return d, true
}

// giveUp 回错误：优先回最后一次真实的上游错误。
func (c *call[M, E]) giveUp(f *failure) {
	if c.lastReal != nil {
		f = c.lastReal
	}
	if f == nil {
		f = &failure{f: c.s.explain(ExplainNoAvailable, explainFailure(http.StatusServiceUnavailable, CodeAPI, "池 "+c.pool.pool.Name+" 没有可用的节点"),
			ExplainInfo{RequestID: c.id, Pool: c.pool.pool.Name, RouteKey: c.ins.RouteKey})}
	}
	c.reply(f)
}

// reply 把失败写给客户端：已提交时在流里写错误，没提交时回错误体。
func (c *call[M, E]) reply(f *failure) {
	w := c.writer(false)
	if c.out.committed() {
		c.enter()
		_ = w.StreamError(c.out, f.f)
		c.leave()
		c.outcome = StreamFailed
		if f.outcome == Truncated {
			c.outcome = Truncated
		}
		return
	}
	c.enter()
	_ = w.Fail(c.out, f.f)
	c.leave()
	c.outcome = Failed
}

// handle 处理一次失败：摘除、换节点、同节点再试或回错。返回下一次要用的节点（同节点再试时）和请求是否结束。
func (c *call[M, E]) handle(n *Node, f *failure) (*Node, bool) {
	switch {
	case f.canceled:
		c.outcome = Disconnected
		return nil, true
	case f.fatal:
		c.reply(f)
		return nil, true
	}
	c.last = f
	if f.real {
		c.lastReal = f
	}
	sig := f.sig
	c.s.log(LevelInfo, "上游尝试失败", "req", c.id, "node", n.ID, "status", f.f.Status, "reason", sig.Reason, "then", int(sig.Then),
		"transport", c.transport, "reused", c.reused, "events", strings.Join(c.events, " "), "message", clip(f.f.Message, 200))
	if !sig.EjectUntil.IsZero() {
		c.ejectNode(n, sig)
	}
	if c.out.committed() {
		c.noteBindFailure(n, sig)
		c.reply(f)
		return nil, true
	}
	c.marks, c.markConv = nil, ""
	switch sig.Then {
	case RetryOther:
		c.noteBindFailure(n, sig)
		c.exclude[nodeKey{n.ID, n.Gen}] = true
		c.cred = nil // 刷新得到的凭据是这个节点的，换节点不能带过去
		return nil, false
	case RetrySame:
		next, done := c.retrySame(n, f)
		if !done && next == nil { // 等太久/刷新失败确定改换号时才改绑
			c.noteBindFailure(n, sig)
		}
		return next, done
	}
	c.reply(f)
	return nil, true
}

func (c *call[M, E]) ejectNode(n *Node, sig Signal) {
	if sig.EjectUntil.IsZero() {
		return
	}
	if n.NoCooldown && sig.Kind != plugin.KindDisabled {
		c.s.log(LevelInfo, "冷却已关，没冷却", "req", c.id, "node", n.ID, "reason", sig.Reason)
		return
	}
	key := ""
	if sig.OnlyKey {
		key = c.ins.RouteKey
		if key == "" {
			key = c.model
		}
		if key == "" {
			c.s.log(LevelInfo, "只冷却模型但不知道模型名，没摘除", "req", c.id, "node", n.ID, "reason", sig.Reason)
			return
		}
	}
	until := c.s.picker.eject(n, key, sig.EjectUntil, c.s.cfg.Now())
	r := c.s.cfg.Reporter
	if r == nil {
		return
	}
	if se, ok := r.(ScopedEjector); ok {
		se.EjectScoped(n.ID, n.Gen, EjectInfo{Key: key, Until: until, Reason: sig.Reason, Kind: string(sig.Kind),
			BackoffBase: sig.BackoffBase, BackoffMax: sig.BackoffMax})
		return
	}
	r.Eject(n.ID, n.Gen, until, sig.Reason)
}

// retrySame 按 RetrySame 等待、刷新凭据。用满次数、超了预算按 Return 处理。
// 要等的比单次等待上限（RetryPolicy.MaxWait）长：不在这个节点上干等，摘除它到那时，换节点（照 CPA
// conductor_selection.go 1942-1955：等待超过 max-retry-interval 不等，冷却照记）。
func (c *call[M, E]) retrySame(n *Node, f *failure) (*Node, bool) {
	sig := f.sig
	rp := c.pool.pool.Retry
	if rp.MaxWait > 0 && sig.Wait > rp.MaxWait {
		es := sig
		es.EjectUntil = c.s.cfg.Now().Add(sig.Wait)
		c.ejectNode(n, es)
		c.exclude[nodeKey{n.ID, n.Gen}] = true
		c.cred = nil
		return nil, false
	}
	c.sameCount[sig.Reason]++
	if c.sameCount[sig.Reason] > max(sig.Times, 1) || c.attempts >= max(rp.MaxAttempts, 1) || !c.s.budget.allow(rp.BudgetRatio) {
		if sig.Exhausted != nil && !c.fallbackUsed {
			ex := *sig.Exhausted
			c.fallbackUsed, c.fallbackAllow = true, true
			if ex.Wait > 0 && !sleep(c.ctx, ex.Wait) {
				c.outcome = Disconnected
				return nil, true
			}
			if ex.Session != nil {
				c.s.sessions.put(c.skey, ex.Session, c.s.cfg.Now())
			}
			c.marks, c.markConv = ex.Marks, n.Converter
			return n, false
		}
		c.reply(f)
		return nil, true
	}
	c.s.budget.retrying.Add(1)
	defer c.s.budget.retrying.Add(-1)
	if !sleep(c.ctx, sig.Wait) {
		c.outcome = Disconnected
		return nil, true
	}
	c.marks, c.markConv = sig.Marks, n.Converter
	if !sig.CredentialInvalid {
		return n, false
	}
	return c.refresh(n)
}

// refresh 报告凭据失效，等新凭据（5.6）。请求最多等 CredentialWait；刷新本身由业务包脱离请求去做。
func (c *call[M, E]) refresh(n *Node) (*Node, bool) {
	wait := c.pool.pool.Retry.CredentialWait
	if wait <= 0 {
		wait = 10 * time.Second
	}
	// 用这次尝试实际发出去的版本，不再重读库：并发请求已经刷到下一版时，重读会把新版本当成失效版本，
	// 让 Invalid 再强制刷一次（防风暴合同，见 host.md、plan-core-sdk.md 5.6）。
	ver := c.sentVersion
	ctx, cancel := context.WithTimeout(c.ctx, wait)
	res := c.s.cfg.Credentials.Invalid(ctx, n.ID, n.Gen, ver)
	timedOut := ctx.Err() != nil
	cancel()
	if c.ctx.Err() != nil {
		c.outcome = Disconnected
		return nil, true
	}
	if res.Kind == Fresh && !timedOut {
		cr := res.Cred
		c.cred = &cr
		return n, false
	}
	c.exclude[nodeKey{n.ID, n.Gen}] = true
	c.cred = nil
	if !timedOut && !res.RetryAfter.IsZero() {
		c.ejectNode(n, Signal{Then: RetryOther, EjectUntil: res.RetryAfter, Reason: res.Reason, Kind: plugin.KindAuth})
	}
	c.last = &failure{f: c.s.explain(ExplainCredential, explainFailure(http.StatusServiceUnavailable, CodeAPI, "节点 "+n.ID+" 的凭据不可用"),
		ExplainInfo{RequestID: c.id, Pool: c.pool.pool.Name, RouteKey: c.ins.RouteKey, Cred: res.Kind}), sig: Signal{Then: RetryOther, Reason: res.Reason}}
	return nil, false
}

func sleep(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// record 在请求结束时把收尾记录交给业务包。
func (c *call[M, E]) record() {
	if c.recorded {
		return
	}
	c.recorded = true
	c.out.finish()
	if c.ctx.Err() != nil {
		c.outcome = Disconnected
	}
	r := c.s.cfg.Reporter
	if r == nil {
		return
	}
	dur := c.s.cfg.Now().Sub(c.start)
	if dur < 0 {
		dur = 0
	}
	rec := Record{RequestID: c.id, Caller: c.caller, Route: c.route, RouteKey: c.ins.RouteKey, Model: c.model, Class: c.ins.Class, Attempts: c.attempts,
		Status: c.out.status, Outcome: c.outcome, Start: c.start, Duration: dur, Meters: c.meters}
	if c.outcome == Completed && c.firstTokenSet {
		ft := c.firstToken
		if ft < 0 {
			ft = 0
		}
		if ft > dur {
			ft = dur
		}
		ms := ft.Milliseconds()
		rec.FirstTokenMS = &ms
	}
	if c.outcome == Disconnected {
		rec.Status = 0
	}
	if c.node != nil {
		rec.Node, rec.Opts = c.node.ID, c.node.Opts
	}
	rec.Transport, rec.UpstreamTransport = "http", c.transport
	if c.ins.ClientStream {
		rec.Transport = "sse"
	}
	if c.outcome != Completed && c.outcome != Disconnected {
		if c.last != nil {
			rec.Fail = c.last.sig.Reason
		}
		rec.Events = strings.Join(c.events, " ")
	}
	r.Record(rec)
}

// enter、leave 是进、出转换器（看门狗计时）。
func (c *call[M, E]) enter() { c.s.guard.enter(c.slot) }
func (c *call[M, E]) leave() { c.s.guard.leave(c.slot) }

// finishWriter 调写者的 Finish（正常结束）。
func (c *call[M, E]) finishWriter() error {
	w := c.writer(false)
	c.enter()
	defer c.leave()
	return w.Finish(c.out)
}

// routeKeyKey 把这次请求的路由键和客户端放进 ctx，给业务包的 Credentials.Get 看
// （例：并发满换号时只问接这个模型、这个客户端的号有没有空）。
type routeKeyKey struct{}

type routeInfo struct {
	key, harness string
	route        Route
}

// RouteKeyFrom 取核心放进 ctx 的路由键；没有时是空串。
func RouteKeyFrom(ctx context.Context) string {
	r, _ := ctx.Value(routeKeyKey{}).(routeInfo)
	return r.key
}

// RouteFrom 取核心放进 ctx 的当前路由；没有时 false。
func RouteFrom(ctx context.Context) (Route, bool) {
	r, ok := ctx.Value(routeKeyKey{}).(routeInfo)
	if !ok || r.route.Pool == "" {
		return Route{}, false
	}
	return r.route, true
}

// HarnessFrom 取核心放进 ctx 的客户端名（Caller.Harness）；没有时是空串。
func HarnessFrom(ctx context.Context) string {
	r, _ := ctx.Value(routeKeyKey{}).(routeInfo)
	return r.harness
}
