// Package auth 是业务包里的凭据：实现新核心的 core.Credentials（设计稿 5.6）。
//
// 每种上游的令牌怎么取、怎么刷新由 Provider 做（以前执行器里的令牌部分：executor/oauth 的刷新合并、数据库租约、
// 比较并交换都照旧）。这里管的是核心要的合同：
//  1. 按“节点 + 世代”取凭据：世代对不上（账号删了又加）就不给。
//  2. 凭据失效时同一节点、同一世代、同一版本只真的刷新一次，别的调用一起等（合并）。
//  3. 请求最多等到它的 ctx 结束；刷新本身脱离请求做（30 秒上限，在 Provider 里），请求走了刷新照样做完。
//  4. 刷新结果分四类：Fresh、Later、Relogin、NoRefresh。
//  5. 替号发的请求（刷新等）用这个节点自己的客户端（Lookup 给），不和别的号共用上游连接。
package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
	"rosetta/core"
)

// Provider 是一种上游的凭据来源。client 是这个号自己的客户端（Lookup 给的），刷新等替号发的请求都用它。
type Provider interface {
	// Credential 取能用的凭据，快过期时先刷新。不可用时返回 *cred.AuthError。
	Credential(ctx context.Context, acct cred.Account, client *http.Client) (core.Credential, error)
	// RefreshVersion 强制刷新：凭据还是 version 那一版才刷，已经换过就返回 nil。
	// 不能刷新（api key）、刷新失败返回 *cred.AuthError；refresh token 还能再用（例如网络错）返回别的错误（稍后再刷时是 *cred.WaitError）。
	RefreshVersion(ctx context.Context, acct cred.Account, version uint64, client *http.Client) error
}

// Lookup 按节点编号找账号、它的凭据来源和它自己的客户端（这个节点的对话请求用的那个：core.Server.NodeClient）。找不到返回 false。
type Lookup func(node string) (account.Account, Provider, *http.Client, bool)

// 凭据不可用时节点摘除多久（以前示例配置的两条规则 credentials-unreadable、auth-broken）。
const (
	MissingFor = 10 * time.Minute // 凭据读不了：一会儿可能就好
	BrokenFor  = 192 * time.Hour  // 令牌不可用（要重新登录、要人工看）：8 天
)

// Credentials 实现 core.Credentials。并发安全。
type Credentials struct {
	lookup Lookup
	now    func() time.Time

	mu      sync.Mutex
	flights map[flightKey]*flight

	bg background // 后台主动刷新（refresh.go）
}

type flightKey struct {
	node         string
	gen, version uint64
}

// flight 是一次正在进行的刷新：同一节点、世代、版本只有一个。
type flight struct {
	done chan struct{}
	err  error
}

// New 建一个 Credentials。now 为 nil 时用 time.Now。
func New(lookup Lookup, now func() time.Time) *Credentials {
	if now == nil {
		now = time.Now
	}
	return &Credentials{lookup: lookup, now: now, flights: map[flightKey]*flight{}}
}

var _ core.Credentials = (*Credentials)(nil)

// find 找账号；世代对不上（账号删了又加，旧的工作进程还拿着旧世代）也算找不到。
func (c *Credentials) find(node string, gen uint64) (account.Account, Provider, *http.Client, error) {
	a, p, cl, ok := c.lookup(node)
	switch {
	case !ok:
		return a, nil, nil, fmt.Errorf("没有账号 %s", node)
	case gen != 0 && a.Gen != gen:
		return a, nil, nil, fmt.Errorf("账号 %s 的世代变了（%d → %d）：删了又加过", node, gen, a.Gen)
	}
	return a, p, cl, nil
}

// Get 见 core.Credentials：取不到时返回 *core.CredError（核心按它摘除节点、换节点）。
func (c *Credentials) Get(ctx context.Context, node string, gen uint64) (core.Credential, error) {
	a, p, cl, err := c.find(node, gen)
	if err != nil {
		return core.Credential{}, &core.CredError{Kind: core.Later, Until: c.now().Add(MissingFor), Err: err}
	}
	cr, err := p.Credential(ctx, a.View(), cl)
	if err != nil {
		return core.Credential{}, c.credError(err)
	}
	return cr, nil
}

// credError：凭据读不了摘除 10 分钟（Later）；令牌不可用摘除 8 天（Relogin）；稍后再刷（*cred.WaitError）摘除到
// 下次刷新的时刻（Later）；别的（例如开通时网络错）当 Later，摘除 10 分钟。
func (c *Credentials) credError(err error) *core.CredError {
	if we, ok := errors.AsType[*cred.WaitError](err); ok {
		return &core.CredError{Kind: core.Later, Until: we.Until, Err: err}
	}
	kind, d := core.Later, MissingFor
	if a, ok := cred.IsAuth(err); ok && a.Reason != cred.AuthMissing {
		kind, d = core.Relogin, BrokenFor
	}
	return &core.CredError{Kind: kind, Until: c.now().Add(d), Err: err}
}

// Invalid 见 core.Credentials：凭据已经换过就直接给新的；没换就刷新（同一节点、世代、版本只刷一次），
// 请求最多等到 ctx 结束，刷新本身不跟着取消。
func (c *Credentials) Invalid(ctx context.Context, node string, gen, version uint64) core.InvalidResult {
	a, p, cl, err := c.find(node, gen)
	if err != nil {
		return core.InvalidResult{Kind: core.Later, RetryAfter: c.now().Add(MissingFor), Reason: "credential"}
	}
	cr, err := p.Credential(ctx, a.View(), cl)
	if err != nil {
		return c.result(err)
	}
	if cr.Version != version {
		return core.InvalidResult{Kind: core.Fresh, Cred: cr}
	}
	f := c.join(ctx, flightKey{node, gen, version}, a, p, cl)
	select {
	case <-ctx.Done():
		return core.InvalidResult{Kind: core.Later, Reason: "credential_wait"}
	case <-f.done:
	}
	if f.err != nil {
		return c.result(f.err)
	}
	cr, err = p.Credential(ctx, a.View(), cl)
	if err != nil {
		return c.result(err)
	}
	return core.InvalidResult{Kind: core.Fresh, Cred: cr}
}

// join 加入或发起这一版凭据的刷新。刷新脱离请求的 ctx 做。
func (c *Credentials) join(ctx context.Context, k flightKey, a account.Account, p Provider, cl *http.Client) *flight {
	c.mu.Lock()
	defer c.mu.Unlock()
	if f, ok := c.flights[k]; ok {
		return f
	}
	f := &flight{done: make(chan struct{})}
	c.flights[k] = f
	go func() {
		f.err = p.RefreshVersion(context.WithoutCancel(ctx), a.View(), k.version, cl)
		c.mu.Lock()
		delete(c.flights, k)
		c.mu.Unlock()
		close(f.done)
	}()
	return f
}

// result 把刷新、取凭据的错误分成四类之一（核心按类摘除、换节点）。
func (c *Credentials) result(err error) core.InvalidResult {
	if we, ok := errors.AsType[*cred.WaitError](err); ok { // 稍后再刷：换节点，摘除到下次刷新的时刻
		return core.InvalidResult{Kind: core.Later, RetryAfter: we.Until, Reason: "credential"}
	}
	a, ok := cred.IsAuth(err)
	switch {
	case !ok:
		return core.InvalidResult{Kind: core.Later, Reason: "credential"} // 网络错等：换节点，不摘除
	case errors.Is(err, cred.ErrNoRefresh):
		return core.InvalidResult{Kind: core.NoRefresh, RetryAfter: c.now().Add(BrokenFor), Reason: "credential"}
	case a.Reason == cred.AuthMissing:
		return core.InvalidResult{Kind: core.Later, RetryAfter: c.now().Add(MissingFor), Reason: "credential"}
	}
	return core.InvalidResult{Kind: core.Relogin, RetryAfter: c.now().Add(BrokenFor), Reason: "credential"}
}
