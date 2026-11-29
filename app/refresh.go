package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"rosetta/admin"
	"rosetta/auth"
	"rosetta/executor/oauth"
)

// 令牌主动刷新（v2-refresh）：后台每 refreshEvery 看一遍当前快照里的号，到时候了就刷（auth.Credentials.RefreshDue）；
// 管理员能手动刷（POST /admin/api/accounts/{id}/refresh、批量）。什么时候算“到时候了”由执行器定（离过期不到它的 Skew，
// 照官方客户端；稍后再刷约好的时刻更晚时用它）。停用的号不在快照里，不刷；要重新登录、要人工看的号不刷。

// refreshEvery 是后台看一遍的间隔：5 秒，照 CPA sdk/cliproxy/auth/conductor_refresh.go 第 29 行 refreshCheckInterval。
// 提前量最短的是 Google 的 10 秒，看得太稀会错过。sub2api 是 5 分钟一轮、提前 30 分钟（config.go 第 2661、2662 行）。
const refreshEvery = 5 * time.Second

// refreshTokens 在后台主动刷新令牌，直到 ctx 结束（Run 起它；交班时 ctx 先结束，新进程接着刷）。
func (g *Gateway) refreshTokens(ctx context.Context) {
	t := time.NewTicker(refreshEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			g.RefreshDue(ctx)
		}
	}
}

// RefreshDue 是后台主动刷新的一轮：当前快照里到时候了的号在后台刷新，不等刷完就返回。
func (g *Gateway) RefreshDue(ctx context.Context) {
	g.creds.RefreshDue(ctx, g.nodeIDs())
}

// nodeIDs 是当前快照里的节点编号（就是号的名字）。
func (g *Gateway) nodeIDs() []string {
	m := g.nodes.Load()
	if m == nil {
		return nil
	}
	ids := make([]string, 0, len(*m))
	for id := range *m {
		ids = append(ids, id)
	}
	return ids
}

// manualRefreshTimeout 是手动刷新最多等多久：一次刷新的上限 30 秒，加上等别的进程放掉租约。
const manualRefreshTimeout = time.Minute

// RefreshToken 马上刷新号 id 的令牌（管理员手动刷新）。成功返回 nil；刷新失败返回给人看的原因（oauth.Why 的中文），
// 不能刷新（被上游停用了、不是登录的号；暂停的号能刷）时返回包着 admin.ErrCannotRefresh 的错误。
func (g *Gateway) RefreshToken(ctx context.Context, id string) error {
	ctx, cancel := context.WithTimeout(ctx, manualRefreshTimeout)
	defer cancel()
	g.catchUp(g.Rosters.Current(ctx)) // 刚停用、刚加的号先进快照
	err := g.creds.RefreshNow(ctx, id)
	switch {
	case err == nil:
		g.log.Info("手动刷新令牌", "account", id)
		return nil
	case errors.Is(err, auth.ErrNoRefresh):
		return fmt.Errorf("%w：%w", admin.ErrCannotRefresh, err)
	}
	g.log.Info("手动刷新令牌失败", "account", id, "err", err)
	return errors.New(oauth.Why(err))
}
