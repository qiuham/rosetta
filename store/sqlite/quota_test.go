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

// 多槽位凭据、额度/套餐/订阅到期的来源归属、换预设清理、改名保留。
func TestCredentialSlotsQuotaAndProvenance(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	a := store.Account{ID: "bl01", Platform: "aliyun", Preset: "bailian_token_plan", Auth: account.AuthAPIKey,
		Billing: account.BillingSubscription, Enabled: true}
	if err := st.AddAccount(ctx, a, store.Credential{AccessToken: "sk-sp-1", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	as, err := st.Accounts(ctx)
	if err != nil || len(as) != 1 || as[0].Preset != a.Preset || as[0].Billing != account.BillingSubscription {
		t.Fatalf("账号读回：%+v %v", as, err)
	}
	if err := st.SaveSlotCredential(ctx, "bl01", "aliyun_oauth", "oauth", store.Credential{AccessToken: "at1", RefreshToken: "rt1",
		ExpiresAt: time.Unix(2000000000, 0), State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	got, err := st.CredentialSlot(ctx, "bl01", "aliyun_oauth")
	if err != nil || got.Kind != "oauth" || got.RefreshToken != "rt1" || got.AccessToken != "at1" || got.ExpiresAt.Unix() != 2000000000 {
		t.Fatalf("OAuth 槽位读回：%+v %v", got, err)
	}
	if err := st.SaveSlotCredential(ctx, "bl01", "aliyun_oauth", "oauth", store.Credential{AccessToken: "at2", RefreshToken: "rt2",
		ExpiresAt: time.Unix(2000000100, 0), State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.CredentialSlot(ctx, "bl01", "aliyun_oauth"); got.RefreshToken != "rt2" || got.AccessToken != "at2" {
		t.Fatalf("重写槽位：%+v", got)
	}
	// 刷新写回要带上原 refresh token 比较（别复活已解除/重新授权的）。
	if ok, err := st.ReplaceSlotCredential(ctx, "bl01", "aliyun_oauth", "old-rt", "rt3", "at3", time.Unix(2000000200, 0)); err != nil || ok {
		t.Fatalf("旧 refresh token 对不上不该写：%v %v", ok, err)
	}
	if got, _ := st.CredentialSlot(ctx, "bl01", "aliyun_oauth"); got.RefreshToken != "rt2" {
		t.Fatalf("不该改：%+v", got)
	}
	if ok, err := st.ReplaceSlotCredential(ctx, "bl01", "aliyun_oauth", "rt2", "rt3", "at3", time.Unix(2000000200, 0)); err != nil || !ok {
		t.Fatalf("对得上要写：%v %v", ok, err)
	}
	if got, _ := st.CredentialSlot(ctx, "bl01", "aliyun_oauth"); got.RefreshToken != "rt3" || got.AccessToken != "at3" {
		t.Fatalf("刷新写回：%+v", got)
	}
	main, err := st.Credential(ctx, "bl01")
	if err != nil || main.AccessToken != "sk-sp-1" || main.RefreshToken != "" {
		t.Fatalf("主凭据不该被槽位写坏：%+v %v", main, err)
	}
	now := time.Now().Truncate(time.Millisecond)
	us := []store.Usage{
		{Gen: as[0].Gen, Account: "bl01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10, ResetAt: now}, SeenAt: now},
		{Gen: as[0].Gen, Account: "bl01", UsageWindow: store.UsageWindow{Minutes: 10080, UsedPercent: 20}, SeenAt: now},
	}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl01", Gen: as[0].Gen, SourceSlot: "aliyun_oauth", Usage: us, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	// 第二次换掉周窗口：同来源旧行不能残留。
	us2 := []store.Usage{{Gen: as[0].Gen, Account: "bl01", UsageWindow: store.UsageWindow{Minutes: 43200, UsedPercent: 30}, SeenAt: now}}
	until := time.Unix(1800000000, 0)
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl01", Gen: as[0].Gen, SourceSlot: "aliyun_oauth", Usage: us2,
		PlanSourceSlot: "aliyun_oauth", PlanKnown: true, Plan: "Pro", UntilKnown: true, SubscriptionUntil: until, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	all, err := st.Usage(ctx)
	if err != nil || len(all) != 1 || all[0].Minutes != 43200 || all[0].UsedPercent != 30 || all[0].SourceSlot != "aliyun_oauth" {
		t.Fatalf("按来源原子替换：%+v %v", all, err)
	}
	ps, err := st.Plans(ctx)
	if err != nil || len(ps) != 1 || ps[0].Name != "Pro" || ps[0].SourceSlot != "aliyun_oauth" || !ps[0].SubscriptionUntil.Equal(until) {
		t.Fatalf("套餐快照：%+v %v", ps, err)
	}
	// 主凭据读出的订阅到期只认 primary 来源，不拿附属槽位的。
	if main, _ := st.Credential(ctx, "bl01"); !main.SubscriptionUntil.IsZero() {
		t.Fatalf("主凭据不该带附属槽位的到期：%+v", main)
	}
	// 三态：PlanKnown 明确为空清套餐名；UntilKnown 为假保留旧到期。
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl01", Gen: as[0].Gen, SourceSlot: "aliyun_oauth", Usage: us2,
		PlanSourceSlot: "aliyun_oauth", PlanKnown: true, Plan: "", UntilKnown: false, SeenAt: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "" || !ps[0].SubscriptionUntil.Equal(until) {
		t.Fatalf("明确没有套餐名要清名、保留到期：%+v", ps)
	}
	// UntilKnown 为真且零值：清到期。
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl01", Gen: as[0].Gen, SourceSlot: "aliyun_oauth", Usage: us2,
		PlanSourceSlot: "aliyun_oauth", PlanKnown: true, Plan: "", UntilKnown: true, SeenAt: now.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || !ps[0].SubscriptionUntil.IsZero() {
		t.Fatalf("明确零值要清到期：%+v", ps)
	}
	// 世代不符不改。
	later := time.Unix(1900000000, 0)
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl01", Gen: as[0].Gen + 99, SourceSlot: "aliyun_oauth", Usage: us,
		PlanSourceSlot: "aliyun_oauth", PlanKnown: true, Plan: "Other", UntilKnown: true, SubscriptionUntil: later, SeenAt: now.Add(3 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if all, _ := st.Usage(ctx); len(all) != 1 || all[0].Minutes != 43200 {
		t.Fatalf("世代不符不该改用量：%+v", all)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "" {
		t.Fatalf("世代不符不该改套餐：%+v", ps)
	}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl01", Gen: as[0].Gen, SourceSlot: "aliyun_oauth",
		Usage: []store.Usage{{Gen: as[0].Gen, Account: "other", UsageWindow: store.UsageWindow{Minutes: 300}}}, SeenAt: now}); err == nil {
		t.Fatal("窗口里别的账号应报错")
	}
	// 主来源的用量不受附属槽位删除影响。
	mainUs := []store.Usage{{Gen: as[0].Gen, Account: "bl01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 5}, SeenAt: now}}
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl01", Gen: as[0].Gen, SourceSlot: "primary", Usage: mainUs, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	// 解除附属槽位：只删它自己的凭据、用量、套餐；主凭据和主用量还在。
	if err := st.DeleteSlotCredential(ctx, "bl01", "aliyun_oauth"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CredentialSlot(ctx, "bl01", "aliyun_oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("解除后槽位应没了：%v", err)
	}
	if all, _ := st.Usage(ctx); len(all) != 1 || all[0].SourceSlot != "primary" || all[0].Minutes != 300 {
		t.Fatalf("解除后只该留主用量：%+v", all)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("解除后附属套餐要清掉：%+v", ps)
	}
	if _, err := st.Credential(ctx, "bl01"); err != nil {
		t.Fatalf("主凭据要留着：%v", err)
	}
	// 主凭据不能通过槽位接口删或写。
	if err := st.DeleteSlotCredential(ctx, "bl01", "primary"); err == nil {
		t.Fatal("主凭据不该能删")
	}
	if err := st.SaveSlotCredential(ctx, "bl01", "primary", "oauth", store.Credential{}); err == nil {
		t.Fatal("主凭据不该能通过槽位接口写")
	}
	// 换预设/计费要清非主槽位、全部用量和套餐。
	if err := st.SaveSlotCredential(ctx, "bl01", "aliyun_oauth", "oauth", store.Credential{AccessToken: "a", RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePlans(ctx, []store.Plan{{Account: "bl01", Gen: as[0].Gen, SourceSlot: "aliyun_oauth", Name: "Pro", SeenAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateAccount(ctx, "bl01", store.AccountChange{Preset: ptr("bailian_api"), Billing: bptr(account.BillingMetered)}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CredentialSlot(ctx, "bl01", "aliyun_oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("换预设要清附属凭据：%v", err)
	}
	if us, _ := st.Usage(ctx); len(us) != 0 {
		t.Fatalf("换预设要清用量：%+v", us)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("换预设要清套餐：%+v", ps)
	}
}

func ptr(s string) *string                    { return &s }
func bptr(b account.Billing) *account.Billing { return &b }

// 有主来源套餐/到期的号（例 Codex 订阅号），删一个没有凭据的附属槽位不能清掉主数据。
func TestDeleteSlotOnlyClearsItsSource(t *testing.T) {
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
	if err := st.DeleteSlotCredential(ctx, "cx01", "aliyun_oauth"); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "cx01"); !got.SubscriptionUntil.Equal(until) {
		t.Fatalf("删无关槽位不该清主订阅到期：%+v", got)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "Max 20x" || ps[0].SourceSlot != "primary" {
		t.Fatalf("删无关槽位不该清主套餐：%+v", ps)
	}
}

// 账号改名要把多槽位凭据和来源数据都迁过去，主/附槽位和到期都不丢。
func TestRenameMovesSlots(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "n.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddAccount(ctx, store.Account{ID: "old", Platform: "aliyun", Preset: "bailian_token_plan", Auth: account.AuthAPIKey,
		Billing: account.BillingSubscription, Enabled: true}, store.Credential{AccessToken: "k", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSlotCredential(ctx, "old", "aliyun_oauth", "oauth", store.Credential{AccessToken: "a", RefreshToken: "r"}); err != nil {
		t.Fatal(err)
	}
	to := "new"
	if err := st.UpdateAccount(ctx, "old", store.AccountChange{RenameTo: &to}); err != nil {
		t.Fatal(err)
	}
	if b, err := st.CredentialSlot(ctx, "new", "aliyun_oauth"); err != nil || b.RefreshToken != "r" {
		t.Fatalf("改名后槽位：%+v %v", b, err)
	}
	if _, err := st.CredentialSlot(ctx, "old", "aliyun_oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("旧名字不该还有槽位：%v", err)
	}
}

// 刷新租约按（账号、槽位）分开：主凭据和附属 OAuth 槽位互不阻塞，同槽位只有一个持有者。
func TestCredentialLeasesPerSlot(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddAccount(ctx, store.Account{ID: "a1", Platform: "aliyun", Auth: account.AuthAPIKey, Enabled: true},
		store.Credential{AccessToken: "k", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	if ok, err := st.AcquireRefreshLease(ctx, "a1", "main-holder", now, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("主槽位租约：%v %v", ok, err)
	}
	if ok, err := st.AcquireCredentialLease(ctx, "a1", "aliyun_oauth", "aux-holder", now, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("附属槽位租约应独立：%v %v", ok, err)
	}
	if ok, err := st.AcquireRefreshLease(ctx, "a1", "other", now, now.Add(time.Minute)); err != nil || ok {
		t.Fatalf("同槽位不该抢到：%v %v", ok, err)
	}
	if ok, err := st.AcquireCredentialLease(ctx, "a1", "aliyun_oauth", "other", now, now.Add(time.Minute)); err != nil || ok {
		t.Fatalf("同附属槽位不该抢到：%v %v", ok, err)
	}
	if err := st.ReleaseCredentialLease(ctx, "a1", "aliyun_oauth", "main-holder"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.AcquireCredentialLease(ctx, "a1", "aliyun_oauth", "other", now, now.Add(time.Minute)); err != nil || ok {
		t.Fatalf("不是持有者释放不该动：%v %v", ok, err)
	}
	if err := st.ReleaseCredentialLease(ctx, "a1", "aliyun_oauth", "aux-holder"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.AcquireCredentialLease(ctx, "a1", "aliyun_oauth", "other", now, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("释放后应能抢到：%v %v", ok, err)
	}
	if _, err := st.AcquireCredentialLease(ctx, "nope", "primary", "h", now, now.Add(time.Minute)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的账号应 ErrNotFound：%v", err)
	}
	// 删除槽位要一并清掉遗留租约，重新授权后能马上刷新。
	if err := st.DeleteSlotCredential(ctx, "a1", "aliyun_oauth"); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.AcquireCredentialLease(ctx, "a1", "aliyun_oauth", "after-delete", now, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("删槽位后租约应清掉：%v %v", ok, err)
	}
}

// 主令牌 SaveTokens 带零订阅到期时清掉主来源的旧到期；ReplaceQuota 的 PlanKnown/UntilKnown 两个三态开关互不牵连。
func TestSaveTokensClearsUntilAndQuotaFlagsIndependent(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "u.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	until := time.Unix(1800000000, 0)
	if err := st.AddAccount(ctx, store.Account{ID: "cx01", Platform: "openai", Auth: account.AuthOAuth,
		Billing: account.BillingSubscription, Enabled: true}, store.Credential{AccessToken: "a", RefreshToken: "r", State: store.StateOK, SubscriptionUntil: until}); err != nil {
		t.Fatal(err)
	}
	as, _ := st.Accounts(ctx)
	if err := st.SavePlans(ctx, []store.Plan{{Account: "cx01", Gen: as[0].Gen, Name: "Plus", SeenAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	cur, err := st.Credential(ctx, "cx01")
	if err != nil || !cur.SubscriptionUntil.Equal(until) {
		t.Fatalf("初始到期：%+v %v", cur, err)
	}
	cur.AccessToken = "a2"
	cur.SubscriptionUntil = time.Time{}
	if err := st.SaveTokens(ctx, "cx01", cur); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Credential(ctx, "cx01"); !got.SubscriptionUntil.IsZero() {
		t.Fatalf("零值应清主到期：%+v", got)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "Plus" || !ps[0].SubscriptionUntil.IsZero() {
		t.Fatalf("套餐名要保留、到期清掉：%+v", ps)
	}
	// 只拿到订阅到期、没拿到套餐名：保留旧名字，只更新到期。
	until2 := time.Unix(1900000000, 0)
	now := time.Now()
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "cx01", Gen: as[0].Gen, SourceSlot: "primary",
		PlanSourceSlot: "primary", PlanKnown: false, UntilKnown: true, SubscriptionUntil: until2, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "Plus" || !ps[0].SubscriptionUntil.Equal(until2) {
		t.Fatalf("只更新到期：%+v", ps)
	}
	// 只拿到套餐名、没拿到到期：保留旧到期。
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "cx01", Gen: as[0].Gen, SourceSlot: "primary",
		PlanSourceSlot: "primary", PlanKnown: true, Plan: "Pro", UntilKnown: false, SeenAt: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "Pro" || !ps[0].SubscriptionUntil.Equal(until2) {
		t.Fatalf("只更新套餐名：%+v", ps)
	}
	// 非主来源槽位没有凭据了：整次结果不写回。
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "cx01", Gen: as[0].Gen, SourceSlot: "aliyun_oauth",
		Usage:          []store.Usage{{Account: "cx01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 9}, SeenAt: now}},
		PlanSourceSlot: "aliyun_oauth", PlanKnown: true, Plan: "Other", SeenAt: now.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if us, _ := st.Usage(ctx); len(us) != 0 {
		t.Fatalf("槽位不在不该写用量：%+v", us)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].Name != "Pro" {
		t.Fatalf("槽位不在不该写套餐：%+v", ps)
	}
}

// MiniMax 形态：用量来源是主 Key、套餐来源是可选附属 OAuth 槽位。附属槽位没授权/已解除时，
// 主槽位的用量照常写；套餐结果不写回。
func TestReplaceQuotaMissingOptionalPlanSlotKeepsPrimaryUsage(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddAccount(ctx, store.Account{ID: "mm01", Platform: "minimax", Preset: "minimax_token_plan",
		Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Enabled: true}, store.Credential{AccessToken: "k", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	as, _ := st.Accounts(ctx)
	now := time.Now()
	us := []store.Usage{{Gen: as[0].Gen, Account: "mm01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 12}, SeenAt: now}}
	// 没有 minimax_oauth 凭据，PlanKnown/UntilKnown 都为假：用量要写。
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "mm01", Gen: as[0].Gen, SourceSlot: "primary",
		Usage: us, PlanSourceSlot: "minimax_oauth", PlanKnown: false, UntilKnown: false, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Usage(ctx); len(got) != 1 || got[0].Minutes != 300 || got[0].SourceSlot != "primary" {
		t.Fatalf("主槽位用量没写入：%+v", got)
	}
	// 带了套餐结果但 minimax_oauth 仍不存在：用量更新，套餐不写。
	us[0].UsedPercent = 25
	us[0].SeenAt = now.Add(time.Second)
	until := time.Unix(1800000000, 0)
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "mm01", Gen: as[0].Gen, SourceSlot: "primary", Usage: us,
		PlanSourceSlot: "minimax_oauth", PlanKnown: true, Plan: "Plus", UntilKnown: true, SubscriptionUntil: until, SeenAt: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.Usage(ctx); len(got) != 1 || got[0].UsedPercent != 25 {
		t.Fatalf("用量应更新：%+v", got)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("槽位不在不该写套餐：%+v", ps)
	}
}

// SavePlans（主凭据流程）不能改写附属来源的套餐快照，也不能把它变成 primary。
func TestSavePlansDoesNotCrossSource(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "sp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddAccount(ctx, store.Account{ID: "bl", Platform: "aliyun", Preset: "bailian_token_plan",
		Auth: account.AuthAPIKey, Billing: account.BillingSubscription, Enabled: true}, store.Credential{AccessToken: "k", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveSlotCredential(ctx, "bl", "aliyun_oauth", "oauth", store.Credential{AccessToken: "at", RefreshToken: "rt", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	as, _ := st.Accounts(ctx)
	now := time.Now()
	until := time.Unix(1800000000, 0)
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "bl", Gen: as[0].Gen, SourceSlot: "aliyun_oauth",
		PlanSourceSlot: "aliyun_oauth", PlanKnown: true, Plan: "Pro", UntilKnown: true, SubscriptionUntil: until, SeenAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePlans(ctx, []store.Plan{{Account: "bl", Gen: as[0].Gen, SourceSlot: "primary", Name: "Wrong", SeenAt: now.Add(time.Second)}}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 1 || ps[0].SourceSlot != "aliyun_oauth" || ps[0].Name != "Pro" || !ps[0].SubscriptionUntil.Equal(until) {
		t.Fatalf("主凭据流程不该改写附属来源套餐：%+v", ps)
	}
	if err := st.DeleteSlotCredential(ctx, "bl", "aliyun_oauth"); err != nil {
		t.Fatal(err)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("删附属槽位要清掉它的套餐：%+v", ps)
	}
}

// credits 单行表只归主槽位；附属槽位写 credits 直接拒绝，不能覆盖主来源。
func TestCreditsRejectNonPrimarySource(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "cr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	if err := st.AddAccount(ctx, store.Account{ID: "a1", Platform: "aliyun", Auth: account.AuthAPIKey, Enabled: true},
		store.Credential{AccessToken: "k", State: store.StateOK}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveCredits(ctx, []store.Credits{{Account: "a1", SourceSlot: "aliyun_oauth", Cards: []store.Card{{ID: "c", Left: 1}}, CardsAt: time.Now()}}); err == nil {
		t.Fatal("附属来源写 credits 应拒绝")
	}
	if cs, _ := st.Credits(ctx); len(cs) != 0 {
		t.Fatalf("不该写入：%+v", cs)
	}
}
