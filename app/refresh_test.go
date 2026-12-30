package app_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/admin"
	"rosetta/store"
)

// newRefreshEnv 建假 Anthropic 和 5 个号，每个登录的号换一对自己的令牌：cc01 快过期；cc02 快过期但被上游停用；
// cc03 还有 1 小时；cc04 还有 1 小时，refresh token 上游不认；ak01 是 api key 号。令牌全是假值。
func newRefreshEnv(t *testing.T) *apiEnv {
	t.Helper()
	e := newAPIEnv(t, `anthropic: {base_url: "{base}", token_url: "{base}/v1/oauth/token", models: ["claude-*"]}`, "",
		apiAccount{id: "cc01", auth: account.AuthOAuth}, apiAccount{id: "cc02", auth: account.AuthOAuth},
		apiAccount{id: "cc03", auth: account.AuthOAuth}, apiAccount{id: "cc04", auth: account.AuthOAuth},
		apiAccount{id: "ak01", auth: account.AuthAPIKey})
	ctx := context.Background()
	st := e.gw.Store
	for id, exp := range map[string]time.Duration{"cc01": time.Minute, "cc02": time.Minute, "cc03": time.Hour, "cc04": time.Hour} {
		c, err := st.Credential(ctx, id, "oauth")
		must(t, err)
		c.AccessToken, c.RefreshToken, c.ExpiresAt = "test-oauth-access-"+id, "test-oauth-refresh-"+id, time.Now().Add(exp)
		must(t, st.SaveTokens(ctx, id, "oauth", c))
		if id != "cc04" {
			e.fa.AddOAuth(c.AccessToken, c.RefreshToken)
		}
	}
	must(t, st.SetAccountEnabled(ctx, "cc02", false, "disable: TOS_VIOLATION"))
	must(t, e.gw.Refresh())
	return e
}

// refreshed 是号 id 上次刷新令牌的结果。
func (e *apiEnv) refreshed(id string) store.RefreshResult {
	e.t.Helper()
	c, err := e.gw.Store.Credential(context.Background(), id, "oauth")
	must(e.t, err)
	return c.Refreshed
}

// 后台主动刷新的一轮（Gateway.RefreshDue）：只刷快照里到时候了的 cc01；被上游停用的 cc02、不快过期的 cc03、cc04 不刷。
func TestRefreshTokensBackground(t *testing.T) {
	e := newRefreshEnv(t)
	e.gw.RefreshDue(context.Background())
	for end := time.Now().Add(5 * time.Second); e.refreshed("cc01").At.IsZero() && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // 不该刷的号如果在刷，也让它刷完
	if r := e.refreshed("cc01"); r.At.IsZero() || r.Error != "" || e.fa.Issued() != 1 {
		t.Fatalf("快过期的 cc01 应在后台刷成功（只刷它一个）：%+v，换了 %d 次", r, e.fa.Issued())
	}
	for _, id := range []string{"cc02", "cc03", "cc04"} {
		if r := e.refreshed(id); !r.At.IsZero() {
			t.Errorf("%s 不该在后台刷：%+v", id, r)
		}
	}
	if c, _ := e.gw.Store.Credential(context.Background(), "cc02", "oauth"); c.AccessToken != "test-oauth-access-cc02" {
		t.Error("停用的 cc02 的令牌被换了")
	}
}

// 暂停的号（人工停用，store.Account.Paused）照样在后台刷新令牌，但不接请求（快照里的节点权重是 0）（用户 11-29 定，照 CPA、sub2api）。
func TestRefreshPaused(t *testing.T) {
	e := newRefreshEnv(t)
	ctx := context.Background()
	must(t, e.gw.Store.SetAccountEnabled(ctx, "cc01", false, store.ReasonManualDisable))
	must(t, e.gw.Refresh())
	if _, ok := e.gw.Core.NodeClient("cc01"); !ok {
		t.Fatal("暂停的 cc01 要在快照里")
	}
	if _, ok := e.gw.Core.NodeClient("cc02"); ok {
		t.Fatal("被上游停用的 cc02 不在快照里")
	}
	e.gw.RefreshDue(ctx)
	for end := time.Now().Add(5 * time.Second); e.refreshed("cc01").At.IsZero() && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
	}
	if r := e.refreshed("cc01"); r.At.IsZero() || r.Error != "" {
		t.Fatalf("暂停的 cc01 也要在后台刷：%+v", r)
	}
}

// 手动刷新（Gateway.RefreshToken）：不快过期也马上刷；停用的号、api key 号不能刷；失败的原因记进数据库。
func TestRefreshTokensManual(t *testing.T) {
	e := newRefreshEnv(t)
	ctx := context.Background()
	if err := e.gw.RefreshToken(ctx, "cc03"); err != nil || e.refreshed("cc03").At.IsZero() || e.fa.Issued() != 1 {
		t.Fatalf("手动刷 cc03：%v，换了 %d 次", err, e.fa.Issued())
	}
	for _, id := range []string{"cc02", "ak01"} {
		if err := e.gw.RefreshToken(ctx, id); !errors.Is(err, admin.ErrCannotRefresh) {
			t.Errorf("%s 不能刷新：%v", id, err)
		}
	}
	if err := e.gw.RefreshToken(ctx, "cc04"); err == nil || err.Error() != "授权已撤销" {
		t.Fatalf("cc04 要失败、原因“授权已撤销”：%v", err)
	}
	if c, _ := e.gw.Store.Credential(ctx, "cc04", "oauth"); c.State != store.StateRelogin || c.Refreshed.Error != "授权已撤销" {
		t.Fatalf("cc04 数据库里：state %q，结果 %+v", c.State, c.Refreshed)
	}
}
