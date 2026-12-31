package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/store"
)

// ReplaceQuota 三态与账号清理；额度查询 OAuth 独立表读写、CAS、清理。
func TestBillingPresetUsageAndQuotaOAuth(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	a := store.Account{ID: "gl01", Platform: "aliyun", Preset: "bailian_token_plan", Auth: account.AuthAPIKey,
		Billing: account.BillingSubscription, Enabled: true}
	if err := st.AddAccount(ctx, a, store.Credential{AccessToken: "k1", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	as, err := st.Accounts(ctx)
	if err != nil || len(as) != 1 || as[0].Preset != a.Preset || as[0].Billing != account.BillingSubscription {
		t.Fatalf("账号读回：%+v %v", as, err)
	}
	gen := as[0].Gen
	if _, ok, err := st.QuotaOAuth(ctx, "gl01"); err != nil || ok {
		t.Fatalf("初始没有额度查询 OAuth：%v %v", ok, err)
	}
	if err := st.SaveQuotaOAuth(ctx, "gl01", store.QuotaOAuth{RefreshToken: "rt1", AccessToken: "at1", ExpiresAt: time.Unix(2000000000, 0)}, true); err != nil {
		t.Fatal(err)
	}
	got, ok, err := st.QuotaOAuth(ctx, "gl01")
	if err != nil || !ok || got.RefreshToken != "rt1" || got.AccessToken != "at1" || got.ExpiresAt.Unix() != 2000000000 {
		t.Fatalf("额度查询 OAuth 读回：%+v %v %v", got, ok, err)
	}
	if ok, err := st.ReplaceQuotaOAuth(ctx, "gl01", "old-rt", store.QuotaOAuth{RefreshToken: "rt3", AccessToken: "at3", ExpiresAt: time.Unix(2000000200, 0)}); err != nil || ok {
		t.Fatalf("旧 refresh token 对不上不该写：%v %v", ok, err)
	}
	if ok, err := st.ReplaceQuotaOAuth(ctx, "gl01", "rt1", store.QuotaOAuth{RefreshToken: "rt2", AccessToken: "at2", ExpiresAt: time.Unix(2000000200, 0)}); err != nil || !ok {
		t.Fatalf("对得上要写：%v %v", ok, err)
	}
	if got, _, _ := st.QuotaOAuth(ctx, "gl01"); got.RefreshToken != "rt2" || got.AccessToken != "at2" {
		t.Fatalf("刷新写回：%+v", got)
	}
	// 刷新回复没带新 refresh token 时保留旧值，只换 access token。
	if ok, err := st.ReplaceQuotaOAuth(ctx, "gl01", "rt2", store.QuotaOAuth{AccessToken: "at3", ExpiresAt: time.Unix(2000000300, 0)}); err != nil || !ok {
		t.Fatalf("空 refresh token 也要能写回：%v %v", ok, err)
	}
	if got, _, _ := st.QuotaOAuth(ctx, "gl01"); got.RefreshToken != "rt2" || got.AccessToken != "at3" {
		t.Fatalf("保留旧 refresh token：%+v", got)
	}
	if ok, err := st.AcquireQuotaOAuthLease(ctx, "gl01", "h1", time.Unix(100, 0), time.Unix(200, 0)); err != nil || !ok {
		t.Fatalf("抢租约：%v %v", ok, err)
	}
	if ok, err := st.AcquireQuotaOAuthLease(ctx, "gl01", "h2", time.Unix(150, 0), time.Unix(250, 0)); err != nil || ok {
		t.Fatalf("别人持有不该抢到：%v %v", ok, err)
	}
	if err := st.ReleaseQuotaOAuthLease(ctx, "gl01", "h1"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.AcquireQuotaOAuthLease(ctx, "gl01", "h2", time.Unix(150, 0), time.Unix(250, 0)); err != nil || !ok {
		t.Fatalf("释放后可抢：%v %v", ok, err)
	}

	now := time.Now().Truncate(time.Millisecond)
	us := []store.Usage{
		{Gen: gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10, ResetAt: now}, SeenAt: now},
		{Gen: gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 10080, UsedPercent: 20}, SeenAt: now},
	}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "gl01", Gen: gen, Usage: us,
		UsageFromQuotaOAuth: true, PlanFromQuotaOAuth: true, PlanKnown: true, Plan: "Pro", UntilKnown: true,
		SubscriptionUntil: time.Unix(1800000000, 0), SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	us2 := []store.Usage{{Gen: gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 43200, UsedPercent: 30}, SeenAt: now.Add(time.Minute)}}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "gl01", Gen: gen, Usage: us2,
		UsageFromQuotaOAuth: true, PlanFromQuotaOAuth: true, PlanKnown: true, Plan: "Pro Plus", UntilKnown: true,
		SubscriptionUntil: time.Unix(1800000100, 0), SeenAt: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	all, err := st.Usage(ctx)
	if err != nil || len(all) != 1 || all[0].Minutes != 43200 || all[0].UsedPercent != 30 {
		t.Fatalf("原子替换：%+v %v", all, err)
	}
	c, _ := st.Credential(ctx, "gl01")
	ps, _ := st.Plans(ctx)
	if !c.SubscriptionUntil.Equal(time.Unix(1800000100, 0)) || len(ps) != 1 || ps[0].Name != "Pro Plus" || !ps[0].SubscriptionUntil.Equal(time.Unix(1800000100, 0)) {
		t.Fatalf("套餐/到期写回：%+v %+v", c, ps)
	}
	// PlanKnown/UntilKnown 为假时保留旧值；空名 PlanKnown=true 只清名保到期。
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "gl01", Gen: gen, Usage: us2,
		UsageFromQuotaOAuth: true, PlanFromQuotaOAuth: true, PlanKnown: true, Plan: "", UntilKnown: false, SeenAt: now.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	ps, _ = st.Plans(ctx)
	if len(ps) != 1 || ps[0].Name != "" || !ps[0].SubscriptionUntil.Equal(time.Unix(1800000100, 0)) {
		t.Fatalf("清名保到期：%+v", ps)
	}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "gl01", Gen: gen + 99, Usage: us, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if all, _ := st.Usage(ctx); len(all) != 1 || all[0].Minutes != 43200 {
		t.Fatalf("世代不符不该改：%+v", all)
	}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "gl01", Gen: gen,
		Usage: []store.Usage{{Gen: gen, Account: "other", UsageWindow: store.UsageWindow{Minutes: 300}}}}); err == nil {
		t.Fatal("窗口里别的账号应报错")
	}
	// 解除额度查询 OAuth：清 OAuth、plans 和由它产生的 usage；主凭据还在。
	if err := st.DeleteQuotaOAuth(ctx, "gl01", true); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.QuotaOAuth(ctx, "gl01"); ok {
		t.Fatal("OAuth 应删掉")
	}
	if ok, err := st.AcquireQuotaOAuthLease(ctx, "gl01", "h1", time.Unix(100, 0), time.Unix(200, 0)); ok || !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有 OAuth 行时抢租约要回 ErrNotFound：%v %v", ok, err)
	}
	if err := st.DeleteQuotaOAuth(ctx, "gl01", true); err != nil {
		t.Fatal("删已经删掉的 OAuth 应幂等：", err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("解除授权要清套餐：%+v", ps)
	}
	if us, _ := st.Usage(ctx); len(us) != 0 {
		t.Fatalf("百炼解除授权要清用量：%+v", us)
	}
	if c, err := st.Credential(ctx, "gl01"); err != nil || c.AccessToken != "k1" {
		t.Fatalf("主凭据要留着：%+v %v", c, err)
	}
	// 没有 OAuth 时迟到查询写回要跳过。
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "gl01", Gen: gen, Usage: us,
		UsageFromQuotaOAuth: true, PlanFromQuotaOAuth: true, PlanKnown: true, Plan: "Ghost", UntilKnown: true, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if us, _ := st.Usage(ctx); len(us) != 0 {
		t.Fatalf("无 OAuth 不该写用量：%+v", us)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("无 OAuth 不该写套餐：%+v", ps)
	}
	// 换预设/计费清 OAuth 与快照。
	if err := st.SaveQuotaOAuth(ctx, "gl01", store.QuotaOAuth{RefreshToken: "r", AccessToken: "a"}, false); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateAccount(ctx, "gl01", store.AccountChange{Preset: ptr("bailian_api"), Billing: bptr(account.BillingMetered)}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := st.QuotaOAuth(ctx, "gl01"); ok {
		t.Fatal("换预设要清额度查询 OAuth")
	}
	if err := st.DeleteQuotaOAuth(ctx, "no-such-account", false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("账号不存在要回 ErrNotFound：%v", err)
	}
}

// MiniMax 的套餐来自查询 OAuth、额度来自 API Key：OAuth 解除后迟到结果不能清掉已有 API Key 额度。
func TestReplaceQuotaMiniMaxLateWriteKeepsUsage(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddAccount(ctx, store.Account{ID: "mm01", Platform: "minimax", Preset: "minimax_token_plan", Auth: account.AuthAPIKey,
		Billing: account.BillingSubscription, Enabled: true}, store.Credential{AccessToken: "k1", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	as, _ := st.Accounts(ctx)
	gen := as[0].Gen
	now := time.Now().Truncate(time.Millisecond)
	apiUsage := []store.Usage{{Gen: gen, Account: "mm01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 12, ResetAt: now}, SeenAt: now}}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "mm01", Gen: gen, Usage: apiUsage,
		PlanFromQuotaOAuth: true, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if us, _ := st.Usage(ctx); len(us) != 1 || us[0].Minutes != 300 {
		t.Fatalf("正常写 API Key 额度：%+v", us)
	}
	// 没有 OAuth 行时，带套餐的迟到结果整份丢弃，API Key 额度保留。
	late := []store.Usage{{Gen: gen, Account: "mm01", UsageWindow: store.UsageWindow{Minutes: 10080, UsedPercent: 99}, SeenAt: now.Add(time.Minute)}}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "mm01", Gen: gen, Usage: late,
		PlanFromQuotaOAuth: true, PlanKnown: true, Plan: "Ghost", UntilKnown: true, SeenAt: now.Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if us, _ := st.Usage(ctx); len(us) != 1 || us[0].Minutes != 300 || us[0].UsedPercent != 12 {
		t.Fatalf("迟到结果不该清掉 API Key 额度：%+v", us)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("没有 OAuth 不该写套餐：%+v", ps)
	}
}

func ptr(s string) *string                    { return &s }
func bptr(b account.Billing) *account.Billing { return &b }

// 没有查询 OAuth 的账号（例 Codex 订阅号）删 OAuth 是幂等的，不能清掉它的套餐和订阅到期。
func TestDeleteQuotaOAuthNoRowIsIdempotent(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	until := time.Unix(1800000000, 0)
	if err := st.AddAccount(ctx, store.Account{ID: "cx01", Platform: "openai", Auth: account.AuthOAuth, Billing: account.BillingSubscription, Enabled: true},
		store.Credential{AccessToken: "a", State: store.StateOK, SubscriptionUntil: until}); err != nil {
		t.Fatal(err)
	}
	as, _ := st.Accounts(ctx)
	if err := st.SavePlans(ctx, []store.Plan{{Account: "cx01", Gen: as[0].Gen, Name: "Max 20x", SeenAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteQuotaOAuth(ctx, "cx01", false); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "cx01"); !got.SubscriptionUntil.Equal(until) {
		t.Fatalf("没有查询凭据不该清订阅到期：%+v", got)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "Max 20x" || !ps[0].SubscriptionUntil.Equal(until) {
		t.Fatalf("没有查询凭据不该清套餐：%+v", ps)
	}
}
