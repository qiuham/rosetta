package sqlite

import (
	"context"
	"path/filepath"
	"strings"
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
	c := store.Credential{AccessToken: "k1", State: store.StateOK, QueryAccessKeyID: "ak1", QuerySecretAccessKey: "sk1"}
	if err := st.AddAccount(ctx, a, c); err != nil {
		t.Fatal(err)
	}
	as, err := st.Accounts(ctx)
	if err != nil || len(as) != 1 || as[0].Preset != a.Preset || as[0].Billing != account.BillingSubscription {
		t.Fatalf("账号读回：%+v %v", as, err)
	}
	got, err := st.Credential(ctx, "gl01")
	if err != nil || got.QueryAccessKeyID != "ak1" || got.QuerySecretAccessKey != "sk1" {
		t.Fatalf("查询凭据读回：%+v %v", got, err)
	}
	if err := st.SaveQueryCredential(ctx, "gl01", "ak2", "sk2"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "gl01"); got.QueryAccessKeyID != "ak2" || got.QuerySecretAccessKey != "sk2" {
		t.Fatalf("改查询凭据：%+v", got)
	}
	now := time.Now().Truncate(time.Millisecond)
	us := []store.Usage{
		{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10, ResetAt: now}, SeenAt: now},
		{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 10080, UsedPercent: 20}, SeenAt: now},
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, us, nil); err != nil {
		t.Fatal(err)
	}
	// 第二次换掉周窗口：旧行不能残留。
	us2 := []store.Usage{{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 43200, UsedPercent: 30}, SeenAt: now}}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, us2, &store.Plan{Account: "gl01", Gen: as[0].Gen, Name: "Pro", SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	all, err := st.Usage(ctx)
	if err != nil || len(all) != 1 || all[0].Minutes != 43200 || all[0].UsedPercent != 30 {
		t.Fatalf("原子替换：%+v %v", all, err)
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen+99, us, nil); err != nil {
		t.Fatal(err)
	}
	if all, _ := st.Usage(ctx); len(all) != 1 || all[0].Minutes != 43200 {
		t.Fatalf("世代不符不该改：%+v", all)
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, []store.Usage{{Gen: as[0].Gen, Account: "other", UsageWindow: store.UsageWindow{Minutes: 300}}}, nil); err == nil {
		t.Fatal("窗口里别的账号应报错")
	}
	if all, _ := st.Usage(ctx); len(all) != 1 || all[0].Minutes != 43200 {
		t.Fatalf("账号不一致不该写：%+v", all)
	}
	if err := st.ReplaceQuota(ctx, "gl01", as[0].Gen, []store.Usage{{Gen: as[0].Gen, Account: "gl01", UsageWindow: store.UsageWindow{Minutes: 300}}}, nil); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("查询没给套餐名要清旧套餐：%+v", ps)
	}
	if err := st.UpdateAccount(ctx, "gl01", store.AccountChange{Preset: ptr("bailian_api"), Billing: bptr(account.BillingMetered)}); err != nil {
		t.Fatal(err)
	}
	as, _ = st.Accounts(ctx)
	if as[0].Preset != "bailian_api" || as[0].Billing != account.BillingMetered {
		t.Fatalf("改计费/预设：%+v", as[0])
	}
	if strings.Contains(got.QuerySecretAccessKey, "sk1") == false {
		t.Fatal("测试自身检查")
	}
}

func ptr(s string) *string                    { return &s }
func bptr(b account.Billing) *account.Billing { return &b }
