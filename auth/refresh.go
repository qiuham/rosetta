package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"rosetta/account"
	"rosetta/sdk/cred"
)

// 主动刷新令牌（v2-refresh）：以前只在用到号时才刷（Credential 里快过期先刷），没请求的号令牌会过期。
// 现在后台定时看一遍快照里的号，到时候了就刷；管理员也能手动刷。刷新用的都是执行器里同一份代码
// （executor/oauth：合并、跨进程租约、失败分类、稍后再刷），这里只决定什么时候叫它。

// Refresher 是能主动刷新令牌的凭据来源（有 refresh token 的执行器：anthropic、openai、google）。
type Refresher interface {
	// NextRefresh 是号 acct 下次刷新令牌的时刻，不发请求。不会自动刷新时返回 false（api key 号、要重新登录、要人工看、
	// 不知道过期时刻）。
	NextRefresh(ctx context.Context, acct cred.Account) (time.Time, bool)
	// Refresh 刷新号 acct 的令牌，请求用 client 发。force 为假时到时候了才发请求，为真时马上发。
	// 失败时返回 *cred.AuthError，或 refresh token 还能再用的错误（稍后再刷）。
	Refresh(ctx context.Context, acct cred.Account, client *http.Client, force bool) error
}

// BackgroundRefreshes 是后台同时最多刷几个号（照 CPA sdk/cliproxy/auth/conductor_refresh.go 第 30 行 refreshMaxConcurrency）。
const BackgroundRefreshes = 16

// ErrNoRefresh 是这个号不能刷新令牌：不在当前快照里（停用了、刚删）、或不是登录的号（api key 号、兼容接口）。
var ErrNoRefresh = errors.New("这个号不能刷新令牌")

// refresher 找节点的账号、它的 Refresher 和客户端；不能刷新时返回包着 ErrNoRefresh 的错误。
func (c *Credentials) refresher(node string) (account.Account, Refresher, *http.Client, error) {
	a, p, cl, ok := c.lookup(node)
	if !ok {
		return a, nil, nil, fmt.Errorf("%w：%s 没在用（停用了，或刚删）", ErrNoRefresh, node)
	}
	r, ok := p.(Refresher)
	if !ok || a.Auth != account.AuthOAuth {
		return a, nil, nil, fmt.Errorf("%w：%s 不是登录的号", ErrNoRefresh, node)
	}
	return a, r, cl, nil
}

// NextRefresh 是节点 node 的号下次刷新令牌的时刻；不会自动刷新时返回 false。
func (c *Credentials) NextRefresh(ctx context.Context, node string) (time.Time, bool) {
	a, r, _, err := c.refresher(node)
	if err != nil {
		return time.Time{}, false
	}
	return r.NextRefresh(ctx, a.View())
}

// RefreshNow 马上刷新节点 node 的号的令牌（管理员手动刷新），等刷完或 ctx 结束。错误见 Refresher.Refresh；
// 不能刷新时返回包着 ErrNoRefresh 的错误。
func (c *Credentials) RefreshNow(ctx context.Context, node string) error {
	a, r, cl, err := c.refresher(node)
	if err != nil {
		return err
	}
	return r.Refresh(ctx, a.View(), cl, true)
}

// background 是后台刷新的状态：正在刷的号（同一个号不叠两个），和同时刷的名额。
type background struct {
	once  sync.Once
	slots chan struct{}
	mu    sync.Mutex
	busy  map[string]bool
}

// RefreshDue 在后台刷新 nodes 里到时候了的号（NextRefresh 不晚于现在），不等刷完就返回。
// 同一个号上一次还没刷完时跳过；同时最多 BackgroundRefreshes 个。停用的号不在快照里，不会在 nodes 里；
// 要重新登录、要人工看的号 NextRefresh 返回 false，不刷。交班时新旧两个进程都在刷：执行器里的租约保证只发一次。
// 结果由执行器记进数据库（store.RefreshResult），这里不另记。
func (c *Credentials) RefreshDue(ctx context.Context, nodes []string) {
	c.bg.once.Do(func() {
		c.bg.slots = make(chan struct{}, BackgroundRefreshes)
		c.bg.busy = map[string]bool{}
	})
	now := c.now()
	for _, n := range nodes {
		a, r, cl, err := c.refresher(n)
		if err != nil {
			continue
		}
		if at, ok := r.NextRefresh(ctx, a.View()); !ok || at.After(now) {
			continue
		}
		c.bg.mu.Lock()
		if c.bg.busy[n] {
			c.bg.mu.Unlock()
			continue
		}
		c.bg.busy[n] = true
		c.bg.mu.Unlock()
		go func() {
			defer func() {
				c.bg.mu.Lock()
				delete(c.bg.busy, n)
				c.bg.mu.Unlock()
			}()
			select {
			case c.bg.slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-c.bg.slots }()
			// 已经开始的刷新不跟调用方（进程退出、配置重载、交班）的 ctx 一起取消（也不带它的截止时间）：刷新要自己做完、
			// 写完结果；超时由执行器管（oauth.refreshTimeout，30 秒）。调用方的 ctx 只决定排队时要不要继续等。
			rctx := context.WithoutCancel(ctx)
			_ = r.Refresh(rctx, a.View(), cl, false) // 结果执行器已经记了；号的摘除照旧，等请求用到时按原来的规矩
		}()
	}
}
