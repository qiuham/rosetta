// Package oauth 是 OAuth 号令牌的通用部分，openai、anthropic 两个执行器共用：
// 读凭据、看状态、快过期时刷新、同一个号同时只刷一次、刷新失败后拦住。
//
// 各家不同的只有“怎么用 refresh token 换新令牌”（地址、请求体、回复格式），由执行器写成 Exchange 交进来。
// 刷新的规矩（docs/host.md 第七节规矩 4）：refresh token 默认当作只能用一次；结果未知（发出去了但没拿到回复）
// 时不再自动刷，凭据的 state 写 needs_human；新令牌先写进数据库，成功后才给请求用。
// refresh token 还能再用时（请求没发出去、上游叫等、这家的 refresh token 不轮换），不写 state，稍后再刷（见 RetryLater）。
// 本包从不打印令牌；错误文字里也不带令牌。
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"rosetta/sdk/convert"
	"rosetta/sdk/cred"

	"rosetta/store"
)

// Store 读写凭据和刷新租约。store.Store 满足它。cred.Store 是执行器也能用的那两个方法；
// 刷新租约见 store.Store.AcquireRefreshLease。
type Store interface {
	cred.Store
	AcquireRefreshLease(ctx context.Context, account, slot, holder string, now, until time.Time) (bool, error)
	ReleaseRefreshLease(ctx context.Context, account, slot, holder string) error
	SaveRefreshResult(ctx context.Context, account, slot string, r store.RefreshResult) error
	SavePlans(ctx context.Context, ps []store.Plan) error // 刷新后认出的订阅套餐（TokenRules.Plan）
}

// Options 是 Tokens 的选项。
type Options struct {
	Creds Store // 必须给
	cred.TokenRules
	Now func() time.Time // nil 时用 time.Now
}

var _ cred.Tokens = (*Tokens)(nil)

// Maker 是交给执行器的 cred.NewTokens：凭据存在 st，时钟是 now（nil 时用 time.Now）。
func Maker(st Store, now func() time.Time) cred.NewTokens {
	return func(r cred.TokenRules) cred.Tokens { return New(Options{Creds: st, TokenRules: r, Now: now}) }
}

// RetryLater 是“稍后再刷”等多久：refresh token 还能再用、上游没说等到什么时候时，到这个时长以前同一个 refresh token
// 不再发刷新请求；旧令牌先过期就提前到过期时刻。照 CPA sdk/cliproxy/auth/conductor_refresh.go 第 32 行 refreshFailureBackoff
// （5 分钟）和第 1921 到 1934 行（不封顶次数，一直按这个间隔再刷；旧令牌还没过期时下次刷新不晚于过期时刻）。
const RetryLater = 5 * time.Minute

// refreshTimeout 是一次刷新的上限：30 秒（设计稿 5.9；CPA claudeRefreshTimeout 也是 30 秒）。
const refreshTimeout = 30 * time.Second

// 刷新租约（跨进程，存在数据库里）：交班时新旧两个进程同时开着同一个库，同一个号同一时刻只有一个进程发刷新。
// 租约比一次刷新的上限长 15 秒：持有者崩了，别人最多等这么久就能抢。没抢到的每 leasePoll 重读一次凭据，
// 看到 Version 变了（对方刷完写进库了）就用库里的新值，不自己刷。
const (
	leaseTTL  = refreshTimeout + 15*time.Second
	leasePoll = 50 * time.Millisecond
)

// holderID 是这个进程在刷新租约里的名字：进程号加随机数（同一台机器上交班的新旧进程不同名）。
func holderID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%d-%x", os.Getpid(), b)
}

// Tokens 管一个执行器全部 OAuth 号的令牌。并发安全。
type Tokens struct {
	opt    Options
	holder string // 刷新租约的持有者名，见 holderID

	mu      sync.Mutex
	flights map[tokenKey]*flight // 按（账号、槽位）：正在进行的刷新
	blocked map[tokenKey]block   // 按（账号、槽位）：刷新失败后在内存里拦住，见 block
	waits   map[tokenKey]wait    // 按（账号、槽位）：稍后再刷，见 WaitError
}

// tokenKey 是内存状态的键：同一账号不同槽位的刷新互不串扰。
type tokenKey struct{ account, slot string }

func keyOf(acct cred.Account) tokenKey { return tokenKey{account: acct.ID, slot: acct.Slot} }

// wait 是稍后再刷（WaitError）：到 until 以前这个 refresh token 不再发刷新请求。
type wait struct {
	rt    [32]byte
	until time.Time
	err   *cred.WaitError
}

// New 建一个 Tokens。
func New(opt Options) *Tokens {
	if opt.ExpiresAt == nil {
		opt.ExpiresAt = func(c cred.Stored) time.Time { return c.ExpiresAt }
	}
	if opt.Now == nil {
		opt.Now = time.Now
	}
	return &Tokens{opt: opt, holder: holderID(), flights: map[tokenKey]*flight{}, blocked: map[tokenKey]block{}, waits: map[tokenKey]wait{}}
}

// flight 是一次正在进行的刷新。同一个账号同时只有一个（自己写的 singleflight）。
type flight struct {
	client *http.Client // 发刷新请求用：发起这次刷新的调用方给的（同一个号的调用方给的是同一个）
	force  bool         // 强制刷新：不看离过期还有多久
	stale  *[32]byte    // 强制刷新时：回 401 的那次请求用的令牌的 sha256；凭据里已经不是它就不刷新
	done   chan struct{}
	err    error
}

// block 是刷新失败后在内存里的拦截。
//
// 数据库里凭据的 state 已经能拦住以后的刷新；内存再拦一层，是为了写数据库也失败的时候（例如磁盘满）
// 仍然不拿可能已作废的 refresh token 再发一次。拦截只对失败时那个 refresh token 有效：
// 人工重新登录、重新加号换了新的 refresh token，就自动放开。重启进程也会放开。
type block struct {
	rt     [32]byte // 失败时 refresh token 的 sha256，不存原文
	reason cred.AuthReason
	err    error
}

// Token 取能用的凭据：不可用时返回 *cred.AuthError；快过期时先刷新。
// 刷新失败但 refresh token 还能再用（例如 DNS 失败）而旧令牌还没过期时，先用旧令牌。刷新请求用 client 发（见 Exchange）。
func (t *Tokens) Token(ctx context.Context, acct cred.Account, client *http.Client) (cred.Stored, error) {
	c, err := t.Usable(ctx, acct)
	if err != nil {
		return c, err
	}
	if !t.expiring(acct, c) {
		return c, nil
	}
	if err := t.refresh(ctx, acct, client, false, nil); err != nil {
		if errors.Is(err, cred.ErrReusable) && t.opt.ExpiresAt(c).After(t.opt.Now()) {
			return c, nil
		}
		return cred.Stored{}, err
	}
	return t.Usable(ctx, acct)
}

// Usable 读凭据并检查状态和内存拦截，不发请求。执行器的 Check 用它。
func (t *Tokens) Usable(ctx context.Context, acct cred.Account) (cred.Stored, error) {
	c, err := t.opt.Creds.Credential(ctx, acct.ID, acct.Slot)
	if err != nil {
		return cred.Stored{}, &cred.AuthError{Account: acct.ID, Reason: cred.AuthMissing, Err: err}
	}
	switch c.State {
	case "", cred.StateOK:
	case cred.StateRelogin:
		return cred.Stored{}, &cred.AuthError{Account: acct.ID, Reason: cred.AuthRelogin, Err: errState(c.State)}
	default:
		return cred.Stored{}, &cred.AuthError{Account: acct.ID, Reason: cred.AuthNeedsHuman, Err: errState(c.State)}
	}
	if b, ok := t.blockedFor(keyOf(acct), c.RefreshToken); ok {
		return cred.Stored{}, &cred.AuthError{Account: acct.ID, Reason: b.reason, Err: b.err}
	}
	return c, nil
}

func errState(state string) error {
	return badState(state)
}

// badState：凭据的 state 不是 ok（以前刷新失败过），不再自动刷新，要重新登录。
type badState string

func (s badState) Error() string {
	return fmt.Sprintf("数据库里凭据的 state 是 %q，要人工处理：重新登录后 rosetta account del、rosetta account add", string(s))
}

// expiring 报告令牌离过期是否不到 Skew。不知道过期时刻时不主动刷新（上游回 401 时 error 规则会强制刷新）。
func (t *Tokens) expiring(acct cred.Account, c cred.Stored) bool {
	exp := t.opt.ExpiresAt(c)
	return !exp.IsZero() && exp.Sub(t.opt.Now()) < t.opt.Skew(acct)
}

func (t *Tokens) blockedFor(key tokenKey, rt string) (block, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	b, ok := t.blocked[key]
	if !ok || b.rt != sha256.Sum256([]byte(rt)) {
		return block{}, false
	}
	return b, true
}

// refresh 加入或发起这个账号的刷新，等它结束。调用方的 ctx 取消时不再等，但刷新照常做完。
// force 为假时，轮到刷新时先重读凭据：别的刷新刚做完、令牌已不快过期，就不发请求。
//
// 强制刷新碰上正在进行的非强制刷新时，先等它结束，再发起自己的：
// 非强制刷新看令牌不快过期就不发请求，强制刷新（上游回了 401）不能跟着跳过。
func (t *Tokens) refresh(ctx context.Context, acct cred.Account, client *http.Client, force bool, stale *[32]byte) error {
	key := keyOf(acct)
	for {
		t.mu.Lock()
		f, ok := t.flights[key]
		if !ok {
			f = &flight{client: client, force: force, stale: stale, done: make(chan struct{})}
			t.flights[key] = f
			go t.fly(context.WithoutCancel(ctx), acct, f)
		}
		t.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
			return ctx.Err()
		}
		if f.err != nil || f.force || !force {
			return f.err
		}
	}
}

func (t *Tokens) fly(ctx context.Context, acct cred.Account, f *flight) {
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	f.err = t.refreshNow(ctx, acct, f.client, f.force, f.stale)
	t.mu.Lock()
	delete(t.flights, keyOf(acct))
	t.mu.Unlock()
	close(f.done)
}

// refreshNow 发一次刷新请求并处理结果。先抢数据库里的刷新租约（见 leaseTTL）：
// 别的进程在刷同一个号时等它刷完，用它写进库的新令牌，不再发一次（refresh token 只能用一次）。
func (t *Tokens) refreshNow(ctx context.Context, acct cred.Account, client *http.Client, force bool, stale *[32]byte) error {
	c, err := t.Usable(ctx, acct)
	if err != nil {
		return err
	}
	rt := sha256.Sum256([]byte(c.RefreshToken))
	if skip, err := t.skip(acct, c, rt, force, stale); skip {
		return err
	}
	changed, err := t.lease(ctx, acct, c.Version)
	if err != nil || changed {
		return err // 别的进程刚刷完（或写了 state）：调用方重读库里的
	}
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = t.opt.Creds.ReleaseRefreshLease(rctx, acct.ID, acct.Slot, t.holder) // 放不掉也没关系：到期自动失效
	}()
	next, reason, err := t.opt.Exchange(ctx, client, acct, c)
	if errors.Is(err, cred.ErrReusable) {
		we := t.later(acct, c, rt, err) // refresh token 还能再用：不写 state，稍后再刷
		t.record(ctx, acct, Why(we))
		return we
	}
	if err != nil {
		return t.failed(ctx, acct, c, reason, err)
	}
	t.mu.Lock()
	delete(t.waits, keyOf(acct))
	t.mu.Unlock()
	next.State = cred.StateOK
	next.Version = c.Version
	if err := t.opt.Creds.SaveTokens(ctx, acct.ID, acct.Slot, next); err != nil {
		if errors.Is(err, cred.ErrConflict) {
			return nil // 租约过期后别人写了更新的：用库里的
		}
		// 新的 refresh token 没存住，旧的已经用掉：只能人工处理。
		return t.failed(ctx, acct, c, cred.AuthNeedsHuman, fmt.Errorf("%w：刷新成功但凭据没写进数据库：%w", errNotSaved, err))
	}
	t.record(ctx, acct, "")
	t.notePlan(ctx, client, acct, next)
	return nil
}

// notePlan 刷新成功后认号的订阅套餐（TokenRules.Plan），认出了记进库。认不出、写不进都不算刷新失败。
func (t *Tokens) notePlan(ctx context.Context, client *http.Client, acct cred.Account, c cred.Stored) {
	if t.opt.Plan == nil {
		return
	}
	if name := t.opt.Plan(ctx, client, acct, c); name != "" {
		_ = t.opt.Creds.SavePlans(ctx, []store.Plan{{Account: acct.ID, SourceSlot: acct.Slot, Name: name, SeenAt: t.opt.Now()}})
	}
}

// failed 是 fail 再记下这次刷新的结果。库里的凭据已被别的进程改过时（fail 返回 nil）不记：结果由那个进程记。
func (t *Tokens) failed(ctx context.Context, acct cred.Account, c cred.Stored, reason cred.AuthReason, err error) error {
	if err := t.fail(ctx, acct, c, reason, err); err != nil {
		t.record(ctx, acct, Why(err))
		return err
	}
	return nil
}

// errNotSaved：刷新成功了，新令牌没写进数据库（旧的 refresh token 已经用掉）。
var errNotSaved = errors.New("新令牌没存住")

// record 记下这次刷新的结果（store.RefreshResult）：why 为空是成功。写不进数据库也不影响刷新本身（只少一条给人看的记录）。
func (t *Tokens) record(ctx context.Context, acct cred.Account, why string) {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = t.opt.Creds.SaveRefreshResult(rctx, acct.ID, acct.Slot, store.RefreshResult{At: t.opt.Now(), Error: why})
}

// Next 是号 acct 下次刷新令牌的时刻（不发请求）：过期前 Skew；稍后再刷约好的时刻更晚时用它。
// 不会自动刷新时返回 false：凭据不能用（要重新登录、要人工看、读不了）、不知道过期时刻。
// 例子：令牌 18:00 过期，Skew 5 分钟 → 17:55；17:55 连不上刷新地址，约好 18:00 再刷 → 18:00。
func (t *Tokens) Next(ctx context.Context, acct cred.Account) (time.Time, bool) {
	c, err := t.Usable(ctx, acct)
	if err != nil {
		return time.Time{}, false
	}
	exp := t.opt.ExpiresAt(c)
	if exp.IsZero() {
		return time.Time{}, false
	}
	next := exp.Add(-t.opt.Skew(acct))
	t.mu.Lock()
	w, ok := t.waits[keyOf(acct)]
	t.mu.Unlock()
	if ok && w.rt == sha256.Sum256([]byte(c.RefreshToken)) && w.until.After(next) {
		next = w.until
	}
	return next, true
}

// Refresh 刷新号 acct 的令牌，用的是和请求里一样的刷新（合并、租约、分类、稍后再刷）。
// force 为假（后台主动刷新）时只在离过期不到 Skew 时才发请求；force 为真（管理员手动刷新）时不看过期时刻，
// 但稍后再刷约好的时刻还没到时也不发（返回 *cred.WaitError），别的请求刚刷过（令牌已经换了）也不再发。错误同 RefreshVersion。
func (t *Tokens) Refresh(ctx context.Context, acct cred.Account, client *http.Client, force bool) error {
	if !force {
		return t.refresh(ctx, acct, client, false, nil)
	}
	c, err := t.Usable(ctx, acct)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(c.AccessToken))
	return t.refresh(ctx, acct, client, true, &sum)
}

// Why 把刷新的错误分成一句给人看的中文原因（store.RefreshResult.Error、网页的号卡片用；暂定名）。不含令牌、账号编号。
// 例：invalid_grant → “授权已撤销”；连接被拒 → “连不上刷新地址”；Anthropic 回 429 → “刷新太频繁”。
func Why(err error) string {
	if err == nil {
		return ""
	}
	if errors.Is(err, convert.ErrNotSent) {
		return "连接刷新地址失败"
	}
	if he, ok := errors.AsType[*cred.HTTPError](err); ok {
		switch {
		case he.Status == http.StatusUnauthorized || cred.IsPermanent(he.Code):
			return "授权已撤销"
		case he.Status == http.StatusTooManyRequests:
			return "刷新太频繁"
		case he.Status >= 500:
			return fmt.Sprintf("刷新接口错误：%d", he.Status)
		}
		return fmt.Sprintf("刷新被拒：%d", he.Status)
	}
	if errors.Is(err, cred.ErrUnknown) {
		return "未收到回复"
	}
	if errors.Is(err, errNotSaved) {
		return errNotSaved.Error()
	}
	if _, ok := errors.AsType[badState](err); ok {
		return "需要重新授权"
	}
	if a, ok := cred.IsAuth(err); ok {
		switch a.Reason {
		case cred.AuthRelogin:
			return "授权已撤销"
		case cred.AuthMissing:
			return "凭证读取失败"
		}
		return "原因未知"
	}
	if errors.Is(err, cred.ErrReusable) {
		return "其他进程正在刷新"
	}
	return "刷新失败"
}

// later 记下稍后再刷：到 WaitError.Until 以前这个 refresh token 不再发刷新请求，返回 *cred.WaitError。
// 执行器给了时刻（例如 Retry-After）就用它；没给就等 RetryLater，旧令牌先过期就提前到过期时刻。
// 例子：10:00:00 刷新请求连不上，旧令牌 10:01:00 过期 → 10:01:00 再刷；旧令牌已过期 → 10:05:00 再刷。
func (t *Tokens) later(acct cred.Account, c cred.Stored, rt [32]byte, err error) *cred.WaitError {
	we, ok := errors.AsType[*cred.WaitError](err)
	if !ok {
		now := t.opt.Now()
		until := now.Add(RetryLater)
		if exp := t.opt.ExpiresAt(c); exp.After(now) && exp.Before(until) {
			until = exp
		}
		we = &cred.WaitError{Until: until, Err: err}
	}
	t.mu.Lock()
	t.waits[keyOf(acct)] = wait{rt: rt, until: we.Until, err: we}
	t.mu.Unlock()
	return we
}

// skip 报告这次不用发刷新请求：令牌不快过期（非强制）；回 401 的那次用的是旧令牌；稍后再刷的时刻还没到（返回它的错误）。
func (t *Tokens) skip(acct cred.Account, c cred.Stored, rt [32]byte, force bool, stale *[32]byte) (bool, error) {
	if !force && !t.expiring(acct, c) {
		return true, nil
	}
	if force && stale != nil && sha256.Sum256([]byte(c.AccessToken)) != *stale {
		return true, nil // 凭据里已经是新的了
	}
	t.mu.Lock()
	w, waiting := t.waits[keyOf(acct)]
	t.mu.Unlock()
	if waiting && w.rt == rt && t.opt.Now().Before(w.until) {
		return true, w.err
	}
	return false, nil
}

// lease 抢这个号的刷新租约。抢到后重读一次凭据：Version 已不是 version（别人刚刷完放掉租约）时放掉租约、
// 返回 changed=true。没抢到时每 leasePoll 重读一次凭据，Version 变了返回 changed=true；
// 等到 ctx 结束（一次刷新的上限）还没变，返回包着 ErrReusable 的错误：这个进程没用 refresh token。
func (t *Tokens) lease(ctx context.Context, acct cred.Account, version int64) (changed bool, err error) {
	for {
		now := t.opt.Now()
		got, err := t.opt.Creds.AcquireRefreshLease(ctx, acct.ID, acct.Slot, t.holder, now, now.Add(leaseTTL))
		if err != nil {
			return false, fmt.Errorf("%w（刷新租约没抢成）：%w", cred.ErrReusable, err)
		}
		c, err := t.Usable(ctx, acct)
		if err == nil && c.Version == version {
			if got {
				return false, nil
			}
		} else {
			if got {
				_ = t.opt.Creds.ReleaseRefreshLease(context.WithoutCancel(ctx), acct.ID, acct.Slot, t.holder)
			}
			return true, err
		}
		select {
		case <-ctx.Done():
			return false, fmt.Errorf("%w（别的进程在刷新这个号，等到超时）：%w", cred.ErrReusable, ctx.Err())
		case <-time.After(leasePoll):
		}
	}
}

// fail 记下刷新失败：数据库里凭据的 state 写成 relogin 或 needs_human，内存里也拦住，返回 *AuthError。
// 库里的凭据已被别的进程改过（cred.ErrConflict）时什么都不写、不拦，返回 nil：调用方重读库里的新值。
func (t *Tokens) fail(ctx context.Context, acct cred.Account, c cred.Stored, reason cred.AuthReason, err error) error {
	state := cred.StateNeedsHuman
	if reason == cred.AuthRelogin {
		state = cred.StateRelogin
	} else {
		reason = cred.AuthNeedsHuman
	}
	c.State = state
	serr := t.opt.Creds.SaveTokens(ctx, acct.ID, acct.Slot, c)
	if errors.Is(serr, cred.ErrConflict) {
		return nil
	}
	if serr != nil {
		err = errors.Join(err, fmt.Errorf("state 也没写进数据库：%w", serr))
	}
	t.mu.Lock()
	t.blocked[keyOf(acct)] = block{rt: sha256.Sum256([]byte(c.RefreshToken)), reason: reason, err: err}
	t.mu.Unlock()
	return &cred.AuthError{Account: acct.ID, Reason: reason, Err: err}
}

// RefreshVersion 强制刷新：凭据里的令牌还是 version 那一版才刷（别的请求已经刷新过就直接返回 nil）。
// 失败时返回 *cred.AuthError，或包着 ErrReusable 的错误（refresh token 还能再用，例如网络错）。调用方的 ctx 取消时不再等，刷新照常做完。
// 刷新请求用 client 发（见 Exchange）。
func (t *Tokens) RefreshVersion(ctx context.Context, acct cred.Account, version uint64, client *http.Client) error {
	c, err := t.Usable(ctx, acct)
	if err != nil {
		return err
	}
	if cred.VersionOf(c.AccessToken) != version {
		return nil
	}
	sum := sha256.Sum256([]byte(c.AccessToken))
	return t.refresh(ctx, acct, client, true, &sum)
}
