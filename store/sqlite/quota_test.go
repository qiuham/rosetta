package sqlite

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/store"
)

// ReplaceQuota 原子替换（额度窗口和套餐名同一事务）；查询凭据单独读写；账号 billing/preset 往返。
func TestBillingPresetUsageAndQueryCredential(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	a := store.Account{ID: "gl01", Platform: "aliyun", Preset: "bailian_token_plan", Auth: account.AuthAPIKey,
		Billing: account.BillingSubscription, Enabled: true}
	c := store.Credential{AccessToken: "k1", State: store.StateOK, QueryOAuthRefreshToken: "rt1", QueryOAuthAccessToken: "at1", QueryOAuthExpiresAt: time.Unix(2000000000, 0)}
	if err := st.AddAccount(ctx, a, c); err != nil {
		t.Fatal(err)
	}
	as, err := st.Accounts(ctx)
	if err != nil || len(as) != 1 || as[0].Preset != a.Preset || as[0].Billing != account.BillingSubscription {
		t.Fatalf("账号读回：%+v %v", as, err)
	}
	got, err := st.Credential(ctx, "gl01")
	if err != nil || got.QueryOAuthRefreshToken != "rt1" || got.QueryOAuthAccessToken != "at1" || got.QueryOAuthExpiresAt.Unix() != 2000000000 {
		t.Fatalf("OAuth 查询凭据读回：%+v %v", got, err)
	}
	if err := st.SaveQueryOAuth(ctx, "gl01", "rt2", "at2", time.Unix(2000000100, 0)); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "gl01"); got.QueryOAuthRefreshToken != "rt2" || got.QueryOAuthAccessToken != "at2" {
		t.Fatalf("改 OAuth 查询凭据：%+v", got)
	}
	// 刷新写回要带上原 refresh token 比较（别复活已解除/重新授权的）。
	if ok, err := st.ReplaceQueryOAuth(ctx, "gl01", "old-rt", "rt3", "at3", time.Unix(2000000200, 0)); err != nil || ok {
		t.Fatalf("旧 refresh token 对不上不该写：%v %v", ok, err)
	}
	if got, _ := st.Credential(ctx, "gl01"); got.QueryOAuthRefreshToken != "rt2" {
		t.Fatalf("不该改：%+v", got)
	}
	if ok, err := st.ReplaceQueryOAuth(ctx, "gl01", "rt2", "rt3", "at3", time.Unix(2000000200, 0)); err != nil || !ok {
		t.Fatalf("对得上要写：%v %v", ok, err)
	}
	if got, _ := st.Credential(ctx, "gl01"); got.QueryOAuthRefreshToken != "rt3" || got.QueryOAuthAccessToken != "at3" {
		t.Fatalf("刷新写回：%+v", got)
	}
	now := time.Now().Truncate(time.Millisecond)
	us := []store.Usage{
		{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10, ResetAt: now}, SeenAt: now},
		{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 10080, UsedPercent: 20}, SeenAt: now},
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, us, nil, nil); err != nil {
		t.Fatal(err)
	}
	// 第二次换掉周窗口：旧行不能残留。
	us2 := []store.Usage{{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 43200, UsedPercent: 30}, SeenAt: now}}
	until := time.Unix(1800000000, 0)
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, us2, &store.Plan{Account: "gl01", Gen: as[0].Gen, Name: "Pro", SeenAt: now}, &until); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "gl01"); got.SubscriptionUntil.Unix() != 1800000000 {
		t.Fatalf("同事务写订阅到期：%+v", got)
	}
	all, err := st.Usage(ctx)
	if err != nil || len(all) != 1 || all[0].Minutes != 43200 || all[0].UsedPercent != 30 {
		t.Fatalf("原子替换：%+v %v", all, err)
	}
	later := time.Unix(1900000000, 0)
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen+99, us, nil, &later); err != nil {
		t.Fatal(err)
	}
	if all, _ := st.Usage(ctx); len(all) != 1 || all[0].Minutes != 43200 {
		t.Fatalf("世代不符不该改：%+v", all)
	}
	if got, _ := st.Credential(ctx, "gl01"); got.SubscriptionUntil.Unix() != 1800000000 {
		t.Fatalf("世代不符不该改订阅到期：%+v", got)
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, []store.Usage{{Gen: as[0].Gen, Account: "other", UsageWindow: store.UsageWindow{Minutes: 300}}}, nil, nil); err == nil {
		t.Fatal("窗口里别的账号应报错")
	}
	if all, _ := st.Usage(ctx); len(all) != 1 || all[0].Minutes != 43200 {
		t.Fatalf("账号不一致不该写：%+v", all)
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, []store.Usage{{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 300}}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("查询没给套餐名要清旧套餐：%+v", ps)
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, []store.Usage{}, &store.Plan{Account: "gl01", Gen: as[0].Gen, Name: "Pro", SeenAt: now}, &until); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveQueryOAuth(ctx, "gl01", "", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "gl01"); got.QueryOAuthRefreshToken != "" || got.QueryOAuthAccessToken != "" || !got.SubscriptionUntil.IsZero() {
		t.Fatalf("解除授权要清凭据和订阅到期：%+v", got)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("解除授权要清套餐：%+v", ps)
	}
	if err := st.UpdateAccount(ctx, "gl01", store.AccountChange{Preset: ptr("bailian_api"), Billing: bptr(account.BillingMetered)}); err != nil {
		t.Fatal(err)
	}
	as, _ = st.Accounts(ctx)
	if as[0].Preset != "bailian_api" || as[0].Billing != account.BillingMetered {
		t.Fatalf("改计费/预设：%+v", as[0])
	}
	if got, _ := st.Credential(ctx, "gl01"); got.QueryOAuthRefreshToken != "" || got.QueryOAuthAccessToken != "" || !got.QueryOAuthExpiresAt.IsZero() || !got.SubscriptionUntil.IsZero() {
		t.Fatalf("换预设/计费要清 OAuth 查询凭据和订阅到期：%+v", got)
	}
}

func ptr(s string) *string                    { return &s }
func bptr(b account.Billing) *account.Billing { return &b }

// 解除 OAuth 查询凭据时，本来就没有查询凭据的账号（例 Codex 订阅号）不能被清掉套餐名和订阅到期日。
func TestClearQueryOAuthOnlyWhenHadCredentials(t *testing.T) {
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
	if err := st.SaveQueryOAuth(ctx, "cx01", "", "", time.Time{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "cx01"); !got.SubscriptionUntil.Equal(until) {
		t.Fatalf("没有查询凭据不该清订阅到期：%+v", got)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "Max 20x" {
		t.Fatalf("没有查询凭据不该清套餐：%+v", ps)
	}
}
