// Package storetest 是 store.Store 的接口契约测试：只依赖接口，每个实现都跑同一套。
// 用法：在实现的测试里调 storetest.Run(t, func(t *testing.T) store.Store { … 建一个空库 … })。
package storetest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/store"
)

// Open 建一个空的 Store，测试结束时由 Run 关掉。
type Open func(t *testing.T) store.Store

// Run 跑全部契约测试，每项一个新库。
func Run(t *testing.T, open Open) {
	for _, c := range []struct {
		name string
		fn   func(t *testing.T, s store.Store)
	}{
		{"账号和凭据", accounts},
		{"号的设置", accountSettings},
		{"账号改名", accountRename},
		{"推理槽位迁移", inferenceSlotUpdate},
		{"用量和套餐来源槽位必须存在", sourceSlotCredential},
		{"删号连带删", deleteCascades},
		{"凭据改写", credentials},
		{"项目编号和令牌分开写", projectAndTokens},
		{"号的身份", clientIdentity},
		{"凭据比较并交换", tokensConflict},
		{"刷新租约", refreshLease},
		{"刷新结果", refreshResult},
		{"客户端 key", keys},
		{"修订号", revision},
		{"冷却", cooldowns},
		{"清掉账号全部冷却", clearCooldowns},
		{"删了又加的号不收旧世代的写", staleGeneration},
		{"版本号和模型清单", catalog},
		{"用量", usage},
		{"重置卡和点数", credits},
		{"订阅套餐", plans},
		{"请求记录", requests},
		{"请求记录翻页和筛选", requestPages},
		{"请求的结局和分组计数", requestCounts},
		{"请求的性能统计", requestMetrics},
		{"用户", users},
		{"改用户踢掉会话", userKicks},
		{"删用户", userDelete},
		{"输错密码上锁", logins},
		{"会话", sessions},
		{"网页登录状态", oauthLogins},
		{"路由规则", routingRules},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := open(t)
			t.Cleanup(func() { _ = s.Close() })
			c.fn(t, s)
		})
	}
}

var ctx = context.Background()

// at 是测试用的时刻，取整到毫秒（实现存毫秒）。
var at = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

func cred(n string) store.Credential {
	return store.Credential{AccessToken: "test-access-" + n, RefreshToken: "test-refresh-" + n, IDToken: "test-id-" + n,
		AccountID: "acct-" + n, ExpiresAt: at.Add(time.Hour), State: store.StateOK}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func add(t *testing.T, s store.Store, id, platform string) {
	t.Helper()
	must(t, s.AddAccount(ctx, store.Account{ID: id, Platform: platform, Enabled: true}, cred(id)))
}

// accountSettings：号的完整配置原样存、原样读；UpdateAccount 只改写了的项，修订号加一；平台和认证方式不在可改的项里。
func accountSettings(t *testing.T, s store.Store) {
	want := store.Account{ID: "ds01", Platform: "deepseek", InferenceSlot: "api_key", Auth: account.AuthAPIKey, Billing: account.BillingMetered, Note: "张三的 key", Proxy: "socks5://127.0.0.1:1080",
		BaseURL: "https://api.deepseek.com/anthropic", Format: "claude", Options: "models: [\"deepseek-*\"]\n", Enabled: true,
		CreatedAt: at, MaxConcurrency: 3}
	must(t, s.AddAccount(ctx, want, cred("1")))
	as, err := s.Accounts(ctx)
	must(t, err)
	if len(as) != 1 || as[0].Gen == 0 {
		t.Fatalf("新号没有世代：%v", as)
	}
	want.Gen = as[0].Gen
	as[0].CreatedAt = as[0].CreatedAt.UTC()
	if len(as) != 1 || fmt.Sprintf("%+v", as[0]) != fmt.Sprintf("%+v", want) {
		t.Fatalf("读回：\n得 %+v\n要 %+v", as, want)
	}
	rev, err := s.Revision(ctx)
	must(t, err)
	note, opts, headers := "改了备注", "", map[string]string{"X-A": "1"}
	must(t, s.UpdateAccount(ctx, "ds01", store.AccountChange{Note: &note, Options: &opts, Headers: &headers}))
	as, err = s.Accounts(ctx)
	must(t, err)
	want.Note, want.Options, want.Headers = note, opts, headers
	as[0].CreatedAt = as[0].CreatedAt.UTC()
	if fmt.Sprintf("%+v", as[0]) != fmt.Sprintf("%+v", want) {
		t.Fatalf("改后：\n得 %+v\n要 %+v", as[0], want)
	}
	if r, _ := s.Revision(ctx); r != rev+1 {
		t.Fatalf("修订号要加一：%d → %d", rev, r)
	}
	if err := s.UpdateAccount(ctx, "nope", store.AccountChange{Note: &note}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号：%v", err)
	}
	if err := s.UpdateAccount(ctx, "nope", store.AccountChange{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号（一项都不改）：%v", err)
	}
	if err := s.AddAccount(ctx, store.Account{ID: "np01"}, cred("2")); err == nil {
		t.Fatal("没写平台的号应报错")
	}
	must(t, s.DeleteAccount(ctx, want.ID))
	must(t, s.AddAccount(ctx, want, cred("2")))
	as, err = s.Accounts(ctx)
	must(t, err)
	if len(as) != 1 || as[0].Gen == want.Gen {
		t.Fatalf("即便创建时间相同，删号重建也要换世代：%+v", as)
	}
}

// accountRename：改名在一个事务里把账号和全部引用（凭据、冷却、模型清单、用量、点数、套餐、待完成的网页登录、
// 请求记录、路由规则里的账号目标）换到新名字；平台目标不动；重名、写法不对报错且不改任何东西。
func accountRename(t *testing.T, s store.Store) {
	add(t, s, "old", "up-a")
	add(t, s, "other", "up-b")
	var genOld uint64
	as, err := s.Accounts(ctx)
	must(t, err)
	for _, a := range as {
		if a.ID == "old" {
			genOld = a.Gen
		}
	}
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "old", Gen: genOld, Model: "", Until: at.Add(time.Hour), Reason: "window_exhausted", Rule: "r", Level: 1}))
	must(t, s.SaveAccountModels(ctx, store.AccountModels{Account: "old", Models: json.RawMessage(`[{"slug":"m1"}]`), FetchedAt: at}))
	must(t, s.SaveUsage(ctx, []store.Usage{{Gen: genOld, Account: "old", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10}, SeenAt: at}}))
	must(t, s.SaveCredits(ctx, []store.Credits{{Account: "old", Balance: 2, HasBalance: true, BalanceAt: at}}))
	must(t, s.SavePlans(ctx, []store.Plan{{Account: "old", Gen: genOld, Name: "Pro", SeenAt: at}}))
	must(t, s.AddRequests(ctx, []store.RequestRecord{{At: at, RequestID: "r1", Account: "old", Status: 200},
		{At: at, RequestID: "r2", Account: "other", Status: 200}}))
	must(t, s.SaveOAuthLogin(ctx, store.OAuthLogin{State: "st-rename", Platform: "p-a", Account: "old", User: "boss",
		CreatedAt: at, ExpiresAt: at.Add(10 * time.Minute)}, at))
	rule := &store.RoutingRule{Pattern: "*", Enabled: true, Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{
		{Type: store.RoutingAccount, TargetID: "old", Weight: 1}, {Type: store.RoutingPlatform, TargetID: "old", Weight: 1}}}}}
	must(t, s.SaveRoutingRule(ctx, rule))
	dup := &store.RoutingRule{Pattern: "dup", Stages: []store.RoutingStage{{Targets: []store.RoutingTarget{
		{Type: store.RoutingAccount, TargetID: "old", Weight: 1}, {Type: store.RoutingAccount, TargetID: "renamed", Weight: 2}}}}}
	must(t, s.SaveRoutingRule(ctx, dup))
	rev, _ := s.Revision(ctx)
	to := "renamed"
	must(t, s.UpdateAccount(ctx, "old", store.AccountChange{RenameTo: &to}))
	if now, _ := s.Revision(ctx); now != rev+1 {
		t.Fatalf("改名修订号加一：%d → %d", rev, now)
	}
	as, err = s.Accounts(ctx)
	must(t, err)
	if len(as) != 2 || as[0].ID != "renamed" || as[0].Gen != genOld {
		t.Fatalf("改名后的账号：%+v", as)
	}
	if _, err := s.Credential(ctx, "old", "oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("旧名字的凭据应没有：%v", err)
	}
	if c, err := s.Credential(ctx, "renamed", "oauth"); err != nil || c.AccessToken != "test-access-old" {
		t.Fatalf("新名字的凭据：%+v %v", c, err)
	}
	if cs, _ := s.Cooldowns(ctx, at); len(cs) != 1 || cs[0].Account != "renamed" {
		t.Fatalf("冷却跟着改：%+v", cs)
	}
	if ms, _ := s.AccountModels(ctx); len(ms) != 1 || ms[0].Account != "renamed" {
		t.Fatalf("模型清单跟着改：%+v", ms)
	}
	if us, _ := s.Usage(ctx); len(us) != 1 || us[0].Account != "renamed" {
		t.Fatalf("用量跟着改：%+v", us)
	}
	if got, want := creditsText(t, s), "renamed [] 0 2"; got != want {
		t.Fatalf("点数跟着改：%s，要 %s", got, want)
	}
	if ps, _ := s.Plans(ctx); len(ps) != 1 || ps[0].Account != "renamed" {
		t.Fatalf("套餐跟着改：%+v", ps)
	}
	rs, err := s.Requests(ctx, store.RequestQuery{RequestFilter: store.RequestFilter{Account: "renamed"}, Limit: 10})
	must(t, err)
	if len(rs) != 1 || rs[0].RequestID != "r1" {
		t.Fatalf("请求记录跟着改：%+v", rs)
	}
	if rs, _ := s.Requests(ctx, store.RequestQuery{RequestFilter: store.RequestFilter{Account: "old"}, Limit: 10}); len(rs) != 0 {
		t.Fatalf("旧名字的请求记录应没有：%+v", rs)
	}
	if l, forbidden, err := s.TakeOAuthLogin(ctx, "st-rename", "boss", at.Add(time.Second)); err != nil || forbidden || l == nil || l.Account != "renamed" {
		t.Fatalf("待完成的网页登录跟着改：%+v %v %v", l, forbidden, err)
	}
	rules, err := s.RoutingRules(ctx)
	must(t, err)
	if len(rules) != 2 || rules[0].Stages[0].Targets[0].TargetID != "renamed" || rules[0].Stages[0].Targets[1].TargetID != "old" {
		t.Fatalf("路由规则只改账号目标：%+v", rules)
	}
	if ts := rules[1].Stages[0].Targets; len(ts) != 1 || ts[0].TargetID != "renamed" {
		t.Fatalf("改名后同阶段重复的账号目标要去重：%+v", ts)
	}
	// 重名、写法不对报错且不改任何东西、不加修订号。
	rev, _ = s.Revision(ctx)
	if err := s.UpdateAccount(ctx, "renamed", store.AccountChange{RenameTo: ptr("other")}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("改到已有名字应返回 ErrExists：%v", err)
	}
	if err := s.UpdateAccount(ctx, "renamed", store.AccountChange{RenameTo: ptr("bad name")}); err == nil {
		t.Fatal("写法不对应报错")
	}
	if now, _ := s.Revision(ctx); now != rev {
		t.Fatalf("失败的不加修订号：%d → %d", rev, now)
	}
	as, _ = s.Accounts(ctx)
	if len(as) != 2 || as[0].ID != "renamed" || as[1].ID != "other" {
		t.Fatalf("失败不该改名：%+v", as)
	}
}

func accounts(t *testing.T, s store.Store) {
	must(t, s.AddAccount(ctx, store.Account{ID: "cx02", Platform: "up-a", Headers: map[string]string{"X-Who": "cx02", "Version": ""},
		Enabled: true, CreatedAt: at}, cred("2")))
	must(t, s.AddAccount(ctx, store.Account{ID: "cx01", Platform: "up-a", Auth: account.AuthAPIKey, CreatedAt: at.Add(time.Second)}, cred("1")))
	if err := s.AddAccount(ctx, store.Account{ID: "cx01", Platform: "up-a"}, cred("1")); !errors.Is(err, store.ErrExists) {
		t.Fatalf("重复的编号应返回 ErrExists：%v", err)
	}
	as, err := s.Accounts(ctx)
	must(t, err)
	if len(as) != 2 || as[0].ID != "cx02" || as[1].ID != "cx01" {
		t.Fatalf("应按加入的先后：%+v", as)
	}
	a := as[0]
	if a.Platform != "up-a" || !a.Enabled || a.Headers["X-Who"] != "cx02" || a.Headers["Version"] != "" || len(a.Headers) != 2 ||
		!a.CreatedAt.Equal(at) {
		t.Fatalf("读回不对：%+v", a)
	}
	if as[1].Enabled || as[1].Headers != nil {
		t.Fatalf("没启用、没请求头：%+v", as[1])
	}
	sameAuth(t, as)
	sameCred(t, s, "cx02", cred("2"))
	if _, err := s.Credential(ctx, "cx09", "oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的账号应返回 ErrNotFound：%v", err)
	}
}

// sameAuth 查凭据类型：cx01 写了 apikey，cx02 没写，是 oauth。
func sameAuth(t *testing.T, as []store.Account) {
	if as[1].Auth != account.AuthAPIKey || as[0].Auth != account.AuthOAuth ||
		as[1].InferenceSlot != "api_key" || as[0].InferenceSlot != "oauth" {
		t.Fatalf("凭据类型和推理槽位：%+v", as)
	}
}

// sameCred 查数据库里的凭据和 want 一样。失败信息不打印令牌。
func sameCred(t *testing.T, s store.Store, id string, want store.Credential) {
	t.Helper()
	c, err := s.Credential(ctx, id, "oauth")
	must(t, err)
	if c.AccessToken != want.AccessToken || c.RefreshToken != want.RefreshToken || c.IDToken != want.IDToken ||
		c.AccountID != want.AccountID || !c.ExpiresAt.Equal(want.ExpiresAt) || c.State != want.State || c.UpdatedAt.IsZero() {
		t.Fatal("凭据读回不对（令牌不打印）")
	}
}

func deleteCascades(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	add(t, s, "cx02", "up-a")
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Until: at.Add(time.Hour), Reason: "manual"}))
	must(t, s.SaveAccountModels(ctx, store.AccountModels{Account: "cx01", Models: json.RawMessage(`[]`), FetchedAt: at}))
	must(t, s.SaveUsage(ctx, []store.Usage{{Account: "cx01", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 5}, SeenAt: at}}))
	must(t, s.DeleteAccount(ctx, "cx01"))
	if err := s.DeleteAccount(ctx, "cx01"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("再删一次应返回 ErrNotFound：%v", err)
	}
	if _, err := s.Credential(ctx, "cx01", "oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("凭据应一起删掉：%v", err)
	}
	cs, err := s.Cooldowns(ctx, at)
	must(t, err)
	ms, err := s.AccountModels(ctx)
	must(t, err)
	us, err := s.Usage(ctx)
	must(t, err)
	if len(cs) != 0 || len(ms) != 0 || len(us) != 0 {
		t.Fatalf("冷却、清单、用量应一起删掉：%v %v %v", cs, ms, us)
	}
	as, err := s.Accounts(ctx)
	must(t, err)
	if len(as) != 1 || as[0].ID != "cx02" {
		t.Fatalf("别的号不受影响：%+v", as)
	}
	// 同一个编号删了能再加。
	add(t, s, "cx01", "up-a")
}

func inferenceSlotUpdate(t *testing.T, s store.Store) {
	c := cred("1")
	c.SubscriptionUntil = at.Add(48 * time.Hour)
	must(t, s.AddAccount(ctx, store.Account{ID: "cx01", Platform: "up-a", Auth: account.AuthOAuth,
		Billing: account.BillingSubscription, Enabled: true}, c))
	as, err := s.Accounts(ctx)
	must(t, err)
	gen := as[0].Gen
	ok, err := s.AcquireRefreshLease(ctx, "cx01", "oauth", "holder", at, at.Add(time.Hour))
	must(t, err)
	if !ok {
		t.Fatal("没抢到旧槽位租约")
	}
	must(t, s.SaveUsage(ctx, []store.Usage{{Account: "cx01", Gen: gen, SourceSlot: "oauth",
		UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10}, SeenAt: at}}))
	must(t, s.SavePlans(ctx, []store.Plan{{Account: "cx01", Gen: gen, SourceSlot: "oauth", Name: "Max", SeenAt: at}}))
	must(t, s.SaveCredits(ctx, []store.Credits{{Account: "cx01", Gen: gen, SourceSlot: "oauth",
		Balance: 12, HasBalance: true, Currency: "USD", BalanceAt: at}}))
	next := "oauth_v2"
	must(t, s.UpdateAccount(ctx, "cx01", store.AccountChange{InferenceSlot: &next}))
	as, err = s.Accounts(ctx)
	must(t, err)
	if as[0].InferenceSlot != next {
		t.Fatalf("推理槽位没改：%+v", as[0])
	}
	if _, err := s.Credential(ctx, "cx01", "oauth"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("旧槽位凭据还在：%v", err)
	}
	if got, err := s.Credential(ctx, "cx01", next); err != nil || got.AccessToken != c.AccessToken || got.SubscriptionUntil.IsZero() {
		t.Fatalf("新槽位凭据/到期：%+v %v", got, err)
	}
	if ok, err := s.AcquireRefreshLease(ctx, "cx01", next, "other", at, at.Add(time.Hour)); err != nil || ok {
		t.Fatalf("租约没搬到新槽位：%v %v", ok, err)
	}
	if us, err := s.Usage(ctx); err != nil || len(us) != 1 || us[0].SourceSlot != next {
		t.Fatalf("用量来源槽位：%+v %v", us, err)
	}
	if ps, err := s.Plans(ctx); err != nil || len(ps) != 1 || ps[0].SourceSlot != next || ps[0].Name != "Max" {
		t.Fatalf("套餐来源槽位：%+v %v", ps, err)
	}
	if cs, err := s.Credits(ctx); err != nil || len(cs) != 1 || cs[0].SourceSlot != next {
		t.Fatalf("点数来源槽位：%+v %v", cs, err)
	}
	// 换预设同时换推理槽位：非推理槽位清掉，推理凭据和点数搬到新槽位。
	must(t, s.SaveSlotCredential(ctx, "cx01", "extra", "oauth", cred("x")))
	preset, next3 := "p2", "oauth_v3"
	must(t, s.UpdateAccount(ctx, "cx01", store.AccountChange{Preset: &preset, InferenceSlot: &next3}))
	if _, err := s.CredentialSlot(ctx, "cx01", "extra"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("换预设要清非推理槽位：%v", err)
	}
	if _, err := s.Credential(ctx, "cx01", next); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("旧推理槽位凭据还在：%v", err)
	}
	if got, err := s.Credential(ctx, "cx01", next3); err != nil || got.AccessToken != c.AccessToken {
		t.Fatalf("新推理槽位凭据：%+v %v", got, err)
	}
	if cs, err := s.Credits(ctx); err != nil || len(cs) != 1 || cs[0].SourceSlot != next3 {
		t.Fatalf("点数来源槽位没跟着推理槽位：%+v %v", cs, err)
	}
	if us, _ := s.Usage(ctx); len(us) != 0 {
		t.Fatalf("换预设要清用量：%+v", us)
	}
	if ps, _ := s.Plans(ctx); len(ps) != 0 {
		t.Fatalf("换预设要清套餐：%+v", ps)
	}
}

func sourceSlotCredential(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	as, err := s.Accounts(ctx)
	must(t, err)
	gen := as[0].Gen
	must(t, s.SaveSlotCredential(ctx, "cx01", "extra", "oauth", cred("x")))
	must(t, s.SaveUsage(ctx, []store.Usage{{Account: "cx01", Gen: gen, SourceSlot: "extra",
		UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10}, SeenAt: at}}))
	must(t, s.SavePlans(ctx, []store.Plan{{Account: "cx01", Gen: gen, SourceSlot: "extra", Name: "Extra", SeenAt: at}}))
	if us, _ := s.Usage(ctx); len(us) != 1 || us[0].SourceSlot != "extra" {
		t.Fatalf("存在的槽位来源应能写用量：%+v", us)
	}
	// 没有的槽位不能写用量/套餐（迟到结果不能重建孤儿来源）。
	must(t, s.SaveUsage(ctx, []store.Usage{{Account: "cx01", Gen: gen, SourceSlot: "ghost",
		UsageWindow: store.UsageWindow{Minutes: 10080, UsedPercent: 90}, SeenAt: at.Add(time.Minute)}}))
	must(t, s.SavePlans(ctx, []store.Plan{{Account: "cx01", Gen: gen, SourceSlot: "ghost", Name: "Ghost", SeenAt: at.Add(time.Minute)}}))
	if us, _ := s.Usage(ctx); len(us) != 1 || us[0].SourceSlot != "extra" {
		t.Fatalf("没有的槽位不该写用量：%+v", us)
	}
	if ps, _ := s.Plans(ctx); len(ps) != 1 || ps[0].Name != "Extra" {
		t.Fatalf("没有的槽位不该写套餐：%+v", ps)
	}
	// 解除槽位后迟到的用量/套餐写回跳过。
	must(t, s.DeleteSlotCredential(ctx, "cx01", "extra"))
	must(t, s.SaveUsage(ctx, []store.Usage{{Account: "cx01", Gen: gen, SourceSlot: "extra",
		UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 20}, SeenAt: at.Add(2 * time.Minute)}}))
	must(t, s.SavePlans(ctx, []store.Plan{{Account: "cx01", Gen: gen, SourceSlot: "extra", Name: "Late", SeenAt: at.Add(2 * time.Minute)}}))
	if us, _ := s.Usage(ctx); len(us) != 0 {
		t.Fatalf("解除槽位后不该写回用量：%+v", us)
	}
	if ps, _ := s.Plans(ctx); len(ps) != 0 {
		t.Fatalf("解除槽位后不该写回套餐：%+v", ps)
	}
}

func credentials(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	before, err := s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	if !before.SubscriptionUntil.IsZero() {
		t.Fatalf("没写订阅到期时应是零值：%v", before.SubscriptionUntil)
	}
	next := cred("new")
	next.ExpiresAt = time.Time{}
	next.State = store.StateRelogin
	next.Version = before.Version
	next.SubscriptionUntil = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC) // 新的 id_token 带来的订阅到期
	must(t, s.SaveTokens(ctx, "cx01", "oauth", next))
	got, err := s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	if got.RefreshToken != next.RefreshToken || got.State != store.StateRelogin || !got.ExpiresAt.IsZero() ||
		got.UpdatedAt.Before(before.UpdatedAt) || !got.SubscriptionUntil.Equal(next.SubscriptionUntil) {
		t.Fatalf("改写后读回不对：state=%q expires=%v subscription=%v", got.State, got.ExpiresAt, got.SubscriptionUntil)
	}
	// 加号时带的订阅到期（导入 sub2api 账号）也存下。
	c := cred("sub")
	c.SubscriptionUntil = time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	must(t, s.AddAccount(ctx, store.Account{ID: "cx03", Platform: "up-a", Enabled: true}, c))
	if got, err := s.Credential(ctx, "cx03", "oauth"); err != nil || !got.SubscriptionUntil.Equal(c.SubscriptionUntil) {
		t.Fatalf("加号时的订阅到期没存下：%v %v", got.SubscriptionUntil, err)
	}
	if err := s.SaveTokens(ctx, "cx09", "oauth", next); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的账号应返回 ErrNotFound：%v", err)
	}
	if err := s.SaveProjectID(ctx, "cx09", "oauth", "p"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的账号应返回 ErrNotFound：%v", err)
	}
}

// projectAndTokens：项目编号和邮箱能写能读；SaveTokens 和 SaveProjectID 只写自己那几列，互不覆盖
// （先开通项目、再拿着不带项目编号的旧凭据刷新令牌，项目编号还在，plan-antigravity.md 4.5）。
func projectAndTokens(t *testing.T, s store.Store) {
	c := cred("1")
	c.Email = "a@example.com"
	must(t, s.AddAccount(ctx, store.Account{ID: "ag01", Platform: "up-a", Auth: account.AuthOAuth, Enabled: true}, c))
	stale, err := s.Credential(ctx, "ag01", "oauth")
	must(t, err)
	must(t, s.SaveProjectID(ctx, "ag01", "oauth", "proj-abc123"))
	stale.AccessToken, stale.RefreshToken = "test-access-2", "test-refresh-2"
	must(t, s.SaveTokens(ctx, "ag01", "oauth", stale))
	got, err := s.Credential(ctx, "ag01", "oauth")
	must(t, err)
	if got.ProjectID != "proj-abc123" || got.Email != "a@example.com" || got.RefreshToken != "test-refresh-2" {
		t.Fatalf("读回：project=%q email=%q 令牌换没换：%v", got.ProjectID, got.Email, got.RefreshToken == "test-refresh-2")
	}
	stale.Email, stale.ProjectID = "b@example.com", ""
	stale.Version++
	must(t, s.SaveTokens(ctx, "ag01", "oauth", stale))
	if got, _ := s.Credential(ctx, "ag01", "oauth"); got.ProjectID != "proj-abc123" || got.Email != "a@example.com" {
		t.Fatalf("SaveTokens 改了别的列：project=%q email=%q", got.ProjectID, got.Email)
	}
}

// clientIdentity：设备编号、组织随凭据存、能读回；SaveClientIdentity 只写非空的那项、不改令牌和版本；账号层的覆盖能改、
// 改了修订号加一；没有的号回 ErrNotFound。
func clientIdentity(t *testing.T, s store.Store) {
	c := cred("1")
	c.DeviceID = strings.Repeat("a1", 32)
	c.OrganizationUUID, c.OrganizationName = "o0", "org0" // 网页登录加号时随凭据一起存
	must(t, s.AddAccount(ctx, store.Account{ID: "cc01", Platform: "up-a", Auth: account.AuthOAuth, Enabled: true}, c))
	before, err := s.Credential(ctx, "cc01", "oauth")
	must(t, err)
	if before.DeviceID != c.DeviceID || before.OrganizationUUID != "o0" || before.OrganizationName != "org0" {
		t.Fatal("设备编号、组织读回不对")
	}
	must(t, s.SaveClientIdentity(ctx, "cc01", "oauth", store.ClientIdentity{AccountID: "00000000-0000-4000-8000-000000000001",
		Email: "a@example.com", OrganizationUUID: "o1", OrganizationName: "org"}))
	got, err := s.Credential(ctx, "cc01", "oauth")
	must(t, err)
	if got.DeviceID != c.DeviceID || got.AccountID != "00000000-0000-4000-8000-000000000001" || got.Version != before.Version ||
		got.AccessToken != before.AccessToken || got.Email != "a@example.com" || got.OrganizationUUID != "o1" || got.OrganizationName != "org" {
		t.Fatal("SaveClientIdentity 只写非空的那项，不改令牌和版本")
	}
	must(t, s.SaveClientIdentity(ctx, "cc01", "oauth", store.ClientIdentity{DeviceID: strings.Repeat("b2", 32)}))
	if got, _ := s.Credential(ctx, "cc01", "oauth"); got.DeviceID != strings.Repeat("b2", 32) || got.AccountID == "" {
		t.Fatal("换设备编号不该清掉账号编号")
	}
	accountIdentity(t, s)
	if err := s.SaveClientIdentity(ctx, "cc09", "oauth", store.ClientIdentity{DeviceID: "x"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号：%v", err)
	}
	if err := s.SetAccountIdentity(ctx, "cc09", nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号：%v", err)
	}
	accountMaxConcurrency(t, s)
}

// accountMaxConcurrency：账号的并发上限能改、读回，改了修订号加一；负数、没有的号报错（clientIdentity 加好 cc01 以后调）。
func accountMaxConcurrency(t *testing.T, s store.Store) {
	if as, _ := s.Accounts(ctx); as[0].MaxConcurrency != 0 {
		t.Fatalf("新加的号默认 0（用配置的默认值）：%d", as[0].MaxConcurrency)
	}
	rev, err := s.Revision(ctx)
	must(t, err)
	must(t, s.SetAccountMaxConcurrency(ctx, "cc01", 7))
	if as, _ := s.Accounts(ctx); as[0].MaxConcurrency != 7 {
		t.Fatalf("读回不对：%d", as[0].MaxConcurrency)
	}
	if r2, _ := s.Revision(ctx); r2 <= rev {
		t.Fatal("改并发上限修订号要加一")
	}
	if err := s.SetAccountMaxConcurrency(ctx, "cc01", -1); err == nil {
		t.Fatal("负数要报错")
	}
	if err := s.SetAccountMaxConcurrency(ctx, "cc09", 1); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号：%v", err)
	}
	must(t, s.SetAccountMaxConcurrency(ctx, "cc01", 0))
	accountEnabled(t, s)
}

// accountEnabled：停用写原因、修订号加一；启用清掉原因；没有的号报错。
func accountEnabled(t *testing.T, s store.Store) {
	rev, err := s.Revision(ctx)
	must(t, err)
	must(t, s.SetAccountEnabled(ctx, "cc01", false, "disable: TOS_VIOLATION"))
	if as, _ := s.Accounts(ctx); as[0].Enabled || as[0].DisabledReason != "disable: TOS_VIOLATION" {
		t.Fatalf("停用以后：%+v", as[0])
	}
	if r2, _ := s.Revision(ctx); r2 <= rev {
		t.Fatal("停用修订号要加一")
	}
	must(t, s.SetAccountEnabled(ctx, "cc01", true, "忽略"))
	if as, _ := s.Accounts(ctx); !as[0].Enabled || as[0].DisabledReason != "" {
		t.Fatalf("启用以后：%+v", as[0])
	}
	if err := s.SetAccountEnabled(ctx, "cc09", true, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的号：%v", err)
	}
}

// accountIdentity：账号层的覆盖能改、读回，改了修订号加一，清掉读回 nil（clientIdentity 加好 cc01 以后调）。
func accountIdentity(t *testing.T, s store.Store) {
	rev, err := s.Revision(ctx)
	must(t, err)
	must(t, s.SetAccountIdentity(ctx, "cc01", map[string]string{"device_id": strings.Repeat("c3", 32)}))
	as, err := s.Accounts(ctx)
	must(t, err)
	if len(as) != 1 || as[0].Identity["device_id"] != strings.Repeat("c3", 32) {
		t.Fatalf("账号层覆盖读回不对：%v", as)
	}
	if r2, _ := s.Revision(ctx); r2 <= rev {
		t.Fatal("改账号层覆盖修订号要加一")
	}
	must(t, s.SetAccountIdentity(ctx, "cc01", nil))
	if as, _ := s.Accounts(ctx); as[0].Identity != nil {
		t.Fatal("清掉覆盖后要读回 nil")
	}
}

// tokensConflict：SaveTokens 拿 Version 比较，库里已经是更新的版本就不写，返回 ErrConflict。
// 例子：交班时旧进程刷新成功写了新令牌，新进程拿着刷新前读到的那份写 relogin，不能盖掉新令牌。
func tokensConflict(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	old, err := s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	fresh := cred("2")
	fresh.Version = old.Version
	must(t, s.SaveTokens(ctx, "cx01", "oauth", fresh))
	got, err := s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	if got.Version == old.Version {
		t.Fatalf("写了以后 Version 应变：%d", got.Version)
	}
	old.State = store.StateRelogin
	if err := s.SaveTokens(ctx, "cx01", "oauth", old); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("拿旧版本写应返回 ErrConflict：%v", err)
	}
	if got, _ := s.Credential(ctx, "cx01", "oauth"); got.RefreshToken != fresh.RefreshToken || got.State != store.StateOK {
		t.Fatalf("旧版本盖掉了新令牌：state=%q", got.State)
	}
}

// refreshLease：同一时刻只有一个持有者；过期的能被别人抢；放掉以后别人能抢；只能放自己的。
func refreshLease(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	lease := func(holder string, now time.Time) bool {
		t.Helper()
		ok, err := s.AcquireRefreshLease(ctx, "cx01", "oauth", holder, now, now.Add(time.Minute))
		must(t, err)
		return ok
	}
	if !lease("a", at) {
		t.Fatal("没人持有时应抢到")
	}
	if lease("b", at.Add(time.Second)) {
		t.Fatal("a 持有时 b 不应抢到")
	}
	if !lease("a", at.Add(time.Second)) {
		t.Fatal("持有者自己再抢应成功（续上）")
	}
	must(t, s.ReleaseRefreshLease(ctx, "cx01", "oauth", "b")) // 不是 b 的，不动
	if lease("b", at.Add(2*time.Second)) {
		t.Fatal("b 放不掉 a 的租约")
	}
	must(t, s.ReleaseRefreshLease(ctx, "cx01", "oauth", "a"))
	if !lease("b", at.Add(2*time.Second)) {
		t.Fatal("a 放掉以后 b 应抢到")
	}
	if !lease("a", at.Add(2*time.Minute)) {
		t.Fatal("b 的租约过期以后 a 应抢到")
	}
	if _, err := s.AcquireRefreshLease(ctx, "cx09", "oauth", "a", at, at.Add(time.Minute)); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的账号应返回 ErrNotFound：%v", err)
	}
}

// refreshResult：记下上次刷新的结果，不加 Version；写失败的 state 不清原因，写回 ok（新令牌到了）清掉原因、留着时刻。
func refreshResult(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	c, err := s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	if !c.Refreshed.At.IsZero() || c.Refreshed.Error != "" {
		t.Fatalf("新号应没刷过：%+v", c.Refreshed)
	}
	fail := store.RefreshResult{At: at, Error: "授权已撤销"}
	must(t, s.SaveRefreshResult(ctx, "cx01", "oauth", fail))
	got, err := s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	if !got.Refreshed.At.Equal(at) || got.Refreshed.Error != fail.Error || got.Version != c.Version {
		t.Fatalf("刷新结果：%+v，Version %d → %d（不该变）", got.Refreshed, c.Version, got.Version)
	}
	got.State = store.StateRelogin
	must(t, s.SaveTokens(ctx, "cx01", "oauth", got))
	got, err = s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	if got.Refreshed.Error != fail.Error {
		t.Fatalf("写 relogin 不该清掉原因：%+v", got.Refreshed)
	}
	next := cred("2")
	next.Version = got.Version
	must(t, s.SaveTokens(ctx, "cx01", "oauth", next))
	got, err = s.Credential(ctx, "cx01", "oauth")
	must(t, err)
	if got.Refreshed.Error != "" || !got.Refreshed.At.Equal(at) {
		t.Fatalf("新令牌到了应清掉原因、留着时刻：%+v", got.Refreshed)
	}
	if err := s.SaveRefreshResult(ctx, "cx09", "oauth", fail); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的账号应返回 ErrNotFound：%v", err)
	}
}

// user 加一个启用的普通用户。
func user(t *testing.T, s store.Store, name string) {
	t.Helper()
	must(t, s.AddUser(ctx, store.User{Name: name, Enabled: true}))
}

func keys(t *testing.T, s store.Store) {
	user(t, s, "bob")
	user(t, s, "amy")
	a, b := sha256.Sum256([]byte("key-a")), sha256.Sum256([]byte("key-b"))
	must(t, s.AddKey(ctx, store.Key{Name: "laptop", SHA256: a, User: "bob", CreatedAt: at}))
	must(t, s.AddKey(ctx, store.Key{Name: "desk", SHA256: b, User: "bob"}))
	if err := s.AddKey(ctx, store.Key{Name: "laptop", SHA256: sha256.Sum256([]byte("c")), User: "bob"}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("重名应返回 ErrExists：%v", err)
	}
	if err := s.AddKey(ctx, store.Key{Name: "up-b", SHA256: a, User: "bob"}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("sha256 重复应返回 ErrExists：%v", err)
	}
	if err := s.AddKey(ctx, store.Key{Name: "x", SHA256: sha256.Sum256([]byte("x")), User: "nobody"}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的用户应返回 ErrNotFound：%v", err)
	}
	must(t, s.SetKeyUser(ctx, "desk", "amy"))
	if err := s.SetKeyUser(ctx, "desk", "nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("改归没有的用户应返回 ErrNotFound：%v", err)
	}
	ks, err := s.Keys(ctx)
	must(t, err)
	if len(ks) != 2 || ks[0].Name != "desk" || ks[0].User != "amy" || ks[1].Name != "laptop" || ks[1].SHA256 != a ||
		ks[1].User != "bob" || !ks[1].CreatedAt.Equal(at) {
		t.Fatalf("应按名字排序：%+v", ks)
	}
	must(t, s.DeleteKey(ctx, "desk"))
	if err := s.DeleteKey(ctx, "desk"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("再删一次应返回 ErrNotFound：%v", err)
	}
}

// revision：加号、删号、加 key、删 key 各加一；改凭据、冷却、用量不变。
func revision(t *testing.T, s store.Store) {
	step := func(what string, fn func() error, delta int64) {
		t.Helper()
		before, err := s.Revision(ctx)
		must(t, err)
		must(t, fn())
		after, err := s.Revision(ctx)
		must(t, err)
		if after-before != delta {
			t.Fatalf("%s：修订号应加 %d，加了 %d", what, delta, after-before)
		}
	}
	sum := sha256.Sum256([]byte("k"))
	step("加用户", func() error { return s.AddUser(ctx, store.User{Name: "bob", Enabled: true}) }, 1)
	step("改用户", func() error { return s.UpdateUser(ctx, "bob", store.UserChange{Note: new("说明")}) }, 1)
	step("改密码", func() error { return s.SetPassword(ctx, "bob", "h", at) }, 0)
	step("加号", func() error {
		return s.AddAccount(ctx, store.Account{ID: "cx01", Platform: "up-a", Enabled: true}, cred("1"))
	}, 1)
	step("加 key", func() error { return s.AddKey(ctx, store.Key{Name: "k", SHA256: sum, User: "bob"}) }, 1)
	step("改凭据", func() error { return s.SaveTokens(ctx, "cx01", "oauth", cred("2")) }, 0) // 新加的号 Version 是 0
	step("冷却", func() error { return s.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Until: at, Reason: "manual"}) }, 0)
	step("删 key", func() error { return s.DeleteKey(ctx, "k") }, 1)
	step("删号", func() error { return s.DeleteAccount(ctx, "cx01") }, 1)
	step("再加一个号", func() error { return s.AddAccount(ctx, store.Account{ID: "cx02", Platform: "up-a"}, cred("1")) }, 1)
	step("加重复的号（失败）", func() error {
		if err := s.AddAccount(ctx, store.Account{ID: "cx02", Platform: "up-a"}, cred("1")); !errors.Is(err, store.ErrExists) {
			return err
		}
		return nil
	}, 0)
}

func cooldowns(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	add(t, s, "cx02", "up-a")
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx02", Until: at.Add(time.Hour), Reason: "rate_limited", Rule: "r1"}))
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Until: at.Add(-time.Minute), Reason: "manual"}))
	cs, err := s.Cooldowns(ctx, at)
	must(t, err)
	if len(cs) != 1 || cs[0].Account != "cx02" || !cs[0].Until.Equal(at.Add(time.Hour)) || cs[0].Reason != "rate_limited" || cs[0].Rule != "r1" {
		t.Fatalf("只回没到期的：%+v", cs)
	}
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Until: at.Add(2 * time.Hour), Reason: "auth", Rule: "r2"}))
	cs, err = s.Cooldowns(ctx, at)
	must(t, err)
	if len(cs) != 2 || cs[0].Account != "cx01" || cs[0].Reason != "auth" {
		t.Fatalf("同一个号盖掉旧的，按编号排序：%+v", cs)
	}
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx02", Model: "gpt-5", Until: at.Add(2 * time.Hour), Reason: "model_missing", Rule: "r3", Level: 3}))
	cs, err = s.Cooldowns(ctx, at)
	must(t, err)
	if len(cs) != 3 || cs[0].Account != "cx01" || cs[1].Account != "cx02" || cs[1].Model != "" ||
		cs[2].Account != "cx02" || cs[2].Model != "gpt-5" || cs[2].Level != 3 || cs[2].Reason != "model_missing" {
		t.Fatalf("按账号、模型分开存，按编号和模型排序：%+v", cs)
	}
}

func catalog(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	add(t, s, "ag01", "up-b")
	must(t, s.SaveAccountModels(ctx, store.AccountModels{Account: "cx01", Models: json.RawMessage(`[{"slug":"m1"}]`), FetchedAt: at}))
	must(t, s.SaveAccountModels(ctx, store.AccountModels{Account: "ag01", Models: json.RawMessage(`[]`), FetchedAt: at}))
	must(t, s.SaveAccountModels(ctx, store.AccountModels{Account: "cx01", Models: json.RawMessage(`[{"slug":"m1"}]`), FetchedAt: at, Error: "回 401"}))
	ms, err := s.AccountModels(ctx)
	must(t, err)
	if len(ms) != 2 || ms[0].Account != "ag01" || ms[1].Account != "cx01" || string(ms[1].Models) != `[{"slug":"m1"}]` ||
		!ms[1].FetchedAt.Equal(at) || ms[1].Error != "回 401" {
		t.Fatalf("全部号，按名字排序：%+v", ms)
	}
}

func usage(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	w := func(minutes int, pct float64, seen time.Time) store.Usage {
		return store.Usage{Account: "cx01", UsageWindow: store.UsageWindow{Minutes: minutes, UsedPercent: pct, ResetAt: at.Add(5 * time.Hour)}, SeenAt: seen}
	}
	must(t, s.SaveUsage(ctx, []store.Usage{w(10080, 40, at), w(300, 12.5, at)}))
	must(t, s.SaveUsage(ctx, []store.Usage{w(300, 20, at.Add(time.Minute)), w(300, 15, at.Add(30*time.Second)),
		{Account: "gone", UsageWindow: store.UsageWindow{Minutes: 300}, SeenAt: at}}))
	us, err := s.Usage(ctx)
	must(t, err)
	if len(us) != 2 || us[0].Minutes != 300 || us[0].UsedPercent != 20 || !us[0].SeenAt.Equal(at.Add(time.Minute)) ||
		!us[0].ResetAt.Equal(at.Add(5*time.Hour)) || us[1].Minutes != 10080 || us[1].UsedPercent != 40 {
		t.Fatalf("每个窗口只留最新的，跳过没有的号：%+v", us)
	}
	// 窗口按 (Scope, Minutes) 分：同样 300 分钟、管不同模型的是不同的窗口；Minutes 0（不知道长度）也能存。
	g := func(scope string, minutes int, pct float64) store.Usage {
		return store.Usage{Account: "cx01", UsageWindow: store.UsageWindow{Scope: scope, Minutes: minutes, UsedPercent: pct}, SeenAt: at}
	}
	must(t, s.SaveUsage(ctx, []store.Usage{g("Gemini Models", 300, 1), g("Claude and GPT models", 300, 2), g("gemini-4-neon-high", 0, 3)}))
	us, err = s.Usage(ctx)
	must(t, err)
	var got []string
	for _, u := range us {
		got = append(got, fmt.Sprintf("%s/%d/%g", u.Scope, u.Minutes, u.UsedPercent))
	}
	if strings.Join(got, ",") != "/300/20,/10080/40,Claude and GPT models/300/2,Gemini Models/300/1,gemini-4-neon-high/0/3" {
		t.Fatalf("按 Scope 分开存、按 Scope 和长度排：%v", got)
	}
}

// credits：卡和余额各按各的时刻存，旧的不盖新的；只写余额不动卡；卡的先后照存的；删号连带删；没有的号跳过。
func credits(t *testing.T, s store.Store) {
	add(t, s, "cc01", "up-a")
	add(t, s, "cx01", "up-b")
	cards := []store.Card{{ID: "g2", Left: 2, ExpiresAt: at.Add(48 * time.Hour), Source: "anthropic"}, {ID: "g1", Left: 1, Source: "anthropic"}}
	must(t, s.SaveCredits(ctx, []store.Credits{{Account: "cc01", Cards: cards, CardsAt: at},
		{Account: "gone", Cards: cards, CardsAt: at}, {Account: "cx01", Balance: 62500.5, HasBalance: true, BalanceAt: at}}))
	must(t, s.SaveCredits(ctx, []store.Credits{{Account: "cc01", Cards: []store.Card{}, CardsAt: at.Add(-time.Minute)}, // 旧的
		{Account: "cc01", Balance: 3, HasBalance: true, BalanceAt: at}}))
	exp := at.Add(48 * time.Hour).Unix()
	if got, want := creditsText(t, s), fmt.Sprintf("cc01 [g2/2/%d/anthropic g1/1/0/anthropic] %d 3 | cx01 [] 0 62500.5", exp, at.Unix()); got != want {
		t.Fatalf("存下的：%s\n要：%s", got, want)
	}
	must(t, s.SaveCredits(ctx, []store.Credits{{Account: "cc01", Cards: []store.Card{}, CardsAt: at.Add(time.Minute)}}))
	must(t, s.DeleteAccount(ctx, "cx01"))
	if got, want := creditsText(t, s), fmt.Sprintf("cc01 [] %d 3", at.Add(time.Minute).Unix()); got != want {
		t.Fatalf("卡用完、删号以后：%s\n要：%s", got, want)
	}
}

// plans：每个号一行，新的盖旧的、旧的不盖新的；没有的号跳过；删号连带删；账号状态里带上。
func plans(t *testing.T, s store.Store) {
	add(t, s, "cc01", "up-a")
	add(t, s, "cx01", "up-b")
	must(t, s.SavePlans(ctx, []store.Plan{{Account: "cc01", Name: "Max 5x", SeenAt: at}, {Account: "gone", Name: "Pro", SeenAt: at},
		{Account: "cx01", Name: "Plus", SeenAt: at}}))
	must(t, s.SavePlans(ctx, []store.Plan{{Account: "cc01", Name: "Max 20x", SeenAt: at.Add(time.Minute)},
		{Account: "cx01", Name: "Free", SeenAt: at.Add(-time.Minute)}})) // cx01 这条是旧的
	text := func() string {
		ps, err := s.Plans(ctx)
		must(t, err)
		var rows []string
		for _, p := range ps {
			rows = append(rows, fmt.Sprintf("%s %s %d", p.Account, p.Name, p.SeenAt.Unix()))
		}
		return strings.Join(rows, " | ")
	}
	if got, want := text(), fmt.Sprintf("cc01 Max 20x %d | cx01 Plus %d", at.Add(time.Minute).Unix(), at.Unix()); got != want {
		t.Fatalf("存下的：%s\n要：%s", got, want)
	}
	st, err := store.AccountStatuses(ctx, s, at)
	must(t, err)
	if len(st) != 2 || st[0].Plan.Name != "Max 20x" || st[1].Plan.Name != "Plus" {
		t.Fatalf("账号状态里的套餐：%+v", st)
	}
	must(t, s.DeleteAccount(ctx, "cx01"))
	if got, want := text(), fmt.Sprintf("cc01 Max 20x %d", at.Add(time.Minute).Unix()); got != want {
		t.Fatalf("删号以后：%s\n要：%s", got, want)
	}
}

// creditsText 把存下的卡、余额写成一行：号 [编号/次数/到期/来源 …] 卡的时刻 余额（没有余额写 -），号之间用 | 隔开。
func creditsText(t *testing.T, s store.Store) string {
	t.Helper()
	cs, err := s.Credits(ctx)
	must(t, err)
	var rows []string
	for _, c := range cs {
		var cards []string
		for _, k := range c.Cards {
			exp := int64(0)
			if !k.ExpiresAt.IsZero() {
				exp = k.ExpiresAt.Unix()
			}
			cards = append(cards, fmt.Sprintf("%s/%d/%d/%s", k.ID, k.Left, exp, k.Source))
		}
		cardsAt, bal := int64(0), "-"
		if !c.CardsAt.IsZero() {
			cardsAt = c.CardsAt.Unix()
		}
		if c.HasBalance {
			bal = fmt.Sprint(c.Balance)
		}
		rows = append(rows, fmt.Sprintf("%s [%s] %d %s", c.Account, strings.Join(cards, " "), cardsAt, bal))
	}
	return strings.Join(rows, " | ")
}

func requests(t *testing.T, s store.Store) {
	rs := []store.RequestRecord{
		{At: at, RequestID: "r1", Key: "laptop", Model: "gpt-6.1-sol", Account: "cx01", Attempts: 1, Status: 200, Millis: 1234,
			Tokens: &store.Tokens{Input: 8000, CacheRead: 90000, CacheWrite: 2000, Output: 500}},
		{At: at.Add(time.Second), RequestID: "r2", Key: "laptop", Status: 400},
	}
	must(t, s.AddRequests(ctx, rs))
	got, err := s.Requests(ctx, store.RequestQuery{Limit: 10})
	must(t, err)
	if len(got) != 2 || got[0].RequestID != "r2" || got[0].Seq == got[1].Seq {
		t.Fatalf("新的在前：%+v", got)
	}
	r := got[1]
	if !r.At.Equal(at) || r.RequestID != "r1" || r.Key != "laptop" || r.Model != "gpt-6.1-sol" || r.Account != "cx01" || r.Attempts != 1 || r.Status != 200 || r.Millis != 1234 {
		t.Fatalf("读回不对：%+v", r)
	}
	requestTokens(t, r, got[0])
	if got, _ := s.Requests(ctx, store.RequestQuery{Limit: 1}); len(got) != 1 {
		t.Fatalf("limit 不生效：%d", len(got))
	}
	requestTests(t, s)
	requestTransport(t, s)
}

// requestTransport：客户端要的回复方式（transport）、上游怎么连的（upstream_transport）、失败原因（fail）、消息种类（events）原样读回；
// 能按 transport 筛（11-29 加，查 502 用）。
func requestTransport(t *testing.T, s store.Store) {
	t.Helper()
	must(t, s.AddRequests(ctx, []store.RequestRecord{{At: at.Add(3 * time.Second), RequestID: "w1", Account: "cx01", Attempts: 2, Status: 502,
		Transport: "sse", UpstreamTransport: "ws", Fail: "empty_body", Events: "response.created response.in_progress response.completed"}}))
	got, err := s.Requests(ctx, store.RequestQuery{RequestFilter: store.RequestFilter{Transport: "sse"}, Limit: 10})
	must(t, err)
	if len(got) != 1 || got[0].RequestID != "w1" || got[0].Transport != "sse" || got[0].UpstreamTransport != "ws" || got[0].Fail != "empty_body" ||
		got[0].Events != "response.created response.in_progress response.completed" {
		t.Fatalf("按 transport 筛、读回：%+v", got)
	}
	got, err = s.Requests(ctx, store.RequestQuery{RequestFilter: store.RequestFilter{Transport: "http"}, Limit: 10})
	must(t, err)
	if len(got) != 0 {
		t.Fatalf("筛 http 不该有 sse 的：%+v", got)
	}
}

// requestTests：测试连接发的请求（Test）照常查得到、照常计数（用户 11-27 定），读回 Test 标记。
func requestTests(t *testing.T, s store.Store) {
	t.Helper()
	must(t, s.AddRequests(ctx, []store.RequestRecord{{At: at.Add(2 * time.Second), RequestID: "t1", Account: "cx01", Attempts: 1, Status: 200, Test: true}}))
	got, err := s.Requests(ctx, store.RequestQuery{Limit: 10})
	must(t, err)
	cs, err := s.CountRequests(ctx, store.RequestCountQuery{})
	must(t, err)
	n := 0
	for _, c := range cs {
		n += c.N
	}
	if len(got) != 3 || n != 3 {
		t.Fatalf("测试请求照常算：查到 %d 行，计数 %d", len(got), n)
	}
	if len(got) != 3 || got[0].RequestID != "t1" || !got[0].Test || got[1].Test {
		t.Fatalf("也算测试请求：%+v", got)
	}
}

// requestTokens：token 数原样读回（r1）；没记用量的（r2）读回 nil，不是 0。
func requestTokens(t *testing.T, r1, r2 store.RequestRecord) {
	t.Helper()
	if r1.Tokens == nil || *r1.Tokens != (store.Tokens{Input: 8000, CacheRead: 90000, CacheWrite: 2000, Output: 500}) || r2.Tokens != nil {
		t.Fatalf("token 数读回不对：%+v %+v", r1.Tokens, r2.Tokens)
	}
}

// requestPages：按时刻倒序翻页，同一时刻的几行不重不漏；按 key、账号、模型、状态码、时间范围筛选。
func requestPages(t *testing.T, s store.Store) {
	var rs []store.RequestRecord
	for i := range 7 {
		status := 200
		if i%3 == 0 {
			status = 429
		}
		rs = append(rs, store.RequestRecord{At: at.Add(time.Duration(i) * time.Second), RequestID: fmt.Sprint("r", i),
			Key: []string{"laptop", "desk"}[i%2], Model: "gpt-6.1-sol", Account: "cx01", Status: status})
	}
	rs[2].At, rs[3].At = at.Add(10*time.Second), at.Add(10*time.Second) // 同一时刻，翻页要靠 Seq 分开
	must(t, s.AddRequests(ctx, rs))
	var seen []string
	q := store.RequestQuery{Limit: 3}
	for range 5 {
		page, err := s.Requests(ctx, q)
		must(t, err)
		for _, r := range page {
			seen = append(seen, r.RequestID)
		}
		if len(page) < q.Limit {
			break
		}
		last := page[len(page)-1]
		q.Before = &store.RequestCursor{At: last.At, Seq: last.Seq}
	}
	if len(seen) != 7 || seen[0] != "r3" || seen[1] != "r2" {
		t.Fatalf("翻页应不重不漏、时刻相同时后写的在前：%v", seen)
	}
	s429 := 429
	cases := map[string]struct {
		q    store.RequestQuery
		want int
	}{
		"key":   {store.RequestQuery{RequestFilter: store.RequestFilter{Key: "desk"}}, 3},
		"状态码":   {store.RequestQuery{RequestFilter: store.RequestFilter{Status: &s429}}, 3},
		"结局":    {store.RequestQuery{RequestFilter: store.RequestFilter{Outcome: store.OutcomeQuota}}, 3},
		"账号模型":  {store.RequestQuery{RequestFilter: store.RequestFilter{Account: "cx01", Model: "gpt-6.1-sol"}}, 7},
		"没有的账号": {store.RequestQuery{RequestFilter: store.RequestFilter{Account: "cx02"}}, 0},
		"时间范围":  {store.RequestQuery{RequestFilter: store.RequestFilter{From: at.Add(time.Second), To: at.Add(10 * time.Second)}}, 4},
	}
	for name, c := range cases {
		got, err := s.Requests(ctx, c.q)
		must(t, err)
		if len(got) != c.want {
			t.Errorf("%s：要 %d 行，有 %d 行", name, c.want, len(got))
		}
	}
}

// requestCounts：每种结局按口径算对；按时间分段、按列分组计数，范围外的不算；按序号取一行。
func requestCounts(t *testing.T, s store.Store) {
	r := func(minute, status, attempts int, platform string, broken bool) store.RequestRecord {
		return store.RequestRecord{At: at.Add(time.Duration(minute) * time.Minute), RequestID: fmt.Sprint("m", minute), Key: "laptop", User: "bob",
			Model: "m1", Platform: platform, Account: "cx01", Attempts: attempts, Status: status, StreamFailed: broken, Millis: 100}
	}
	must(t, s.AddRequests(ctx, []store.RequestRecord{
		r(-1, 200, 1, "codex", false),  // 范围外
		r(0, 200, 1, "codex", false),   // ok
		r(1, 200, 1, "codex", true),    // 流里出错：upstream_error
		r(2, 0, 1, "codex", false),     // client_gone
		r(3, 429, 2, "codex", false),   // quota
		r(4, 400, 1, "claude", false),  // client_error
		r(5, 503, 0, "claude", false),  // no_account
		r(65, 502, 3, "claude", false), // upstream_error，第 1 段
		r(120, 200, 1, "codex", false), // 范围外
	}))
	// 带 token 数的几行（别的行没有用量，合计时不算）
	tok := func(minute int, t store.Tokens) store.RequestRecord {
		x := r(minute, 200, 1, "codex", false)
		x.RequestID, x.Tokens = fmt.Sprint("t", minute), &t
		return x
	}
	must(t, s.AddRequests(ctx, []store.RequestRecord{tok(-2, store.Tokens{Input: 1, CacheRead: 1, CacheWrite: 1, Output: 1}), // 范围外
		tok(6, store.Tokens{Input: 100, CacheRead: 900, Output: 50}), tok(7, store.Tokens{Input: 10, CacheWrite: 20, Output: 5})}))
	all, err := s.Requests(ctx, store.RequestQuery{Limit: 20})
	must(t, err)
	var got []string
	for _, x := range all {
		got = append(got, fmt.Sprint(x.RequestID, "=", x.Outcome))
	}
	if g, w := strings.Join(got, " "), "m120=ok m65=upstream_error t7=ok t6=ok m5=no_account m4=client_error m3=quota m2=client_gone "+
		"m1=upstream_error m0=ok m-1=ok t-2=ok"; g != w {
		t.Fatalf("结局：\n得 %s\n要 %s", g, w)
	}
	if x := all[8]; fmt.Sprint(x.StreamFailed, x.User, x.Platform) != "truebobcodex" {
		t.Fatalf("读回不对：%+v", x)
	}
	one, err := s.Requests(ctx, store.RequestQuery{Seq: all[0].Seq})
	must(t, err)
	if len(one) != 1 || one[0].RequestID != all[0].RequestID {
		t.Fatalf("按序号取一行：%+v", one)
	}
	f := store.RequestFilter{From: at, To: at.Add(2 * time.Hour)}
	cs, err := s.CountRequests(ctx, store.RequestCountQuery{RequestFilter: f, Origin: at, Step: time.Hour, By: store.DimPlatform})
	must(t, err)
	if g, w := countsText(cs), "0/claude/client_error/400=1 0/claude/no_account/503=1 0/codex/client_gone/0=1 0/codex/ok/200=3 "+
		"0/codex/quota/429=1 0/codex/upstream_error/200=1 1/claude/upstream_error/502=1 耗时 900 token {110 900 20 55}"; g != w {
		t.Fatalf("分组计数：\n得 %s\n要 %s", g, w)
	}
	f.Platform = "claude"
	cs, err = s.CountRequests(ctx, store.RequestCountQuery{RequestFilter: f})
	must(t, err)
	if g, w := countsText(cs), "0//client_error/400=1 0//no_account/503=1 0//upstream_error/502=1 耗时 300 token {0 0 0 0}"; g != w {
		t.Fatalf("不分段不分组、按平台筛：\n得 %s\n要 %s", g, w)
	}
	for _, c := range cs {
		if c.Status == 502 && !c.Last.Equal(at.Add(65*time.Minute)) {
			t.Fatalf("最晚的时刻：%v", c.Last)
		}
	}
	if _, err := s.CountRequests(ctx, store.RequestCountQuery{RequestFilter: f, Origin: at.Add(time.Minute), Step: time.Hour}); err == nil {
		t.Fatal("Origin 晚于 From 应报错")
	}
}

// requestMetrics：成功请求的耗时、首字、输出速度按时间槽和列分组；失败、测试连接、没有 transport 的本地数 token 不算。
func requestMetrics(t *testing.T, s store.Store) {
	r := func(minute int, id string, status int, millis int64, first *int64, out int64, tokens bool, test bool, transport string) store.RequestRecord {
		x := store.RequestRecord{At: at.Add(time.Duration(minute) * time.Minute), RequestID: id, Key: "laptop", User: "bob",
			Model: "m1", Platform: "openai", Account: "cx01", Attempts: 1, Status: status, Millis: millis, FirstTokenMS: first,
			Test: test, Transport: transport}
		if tokens {
			x.Tokens = &store.Tokens{Input: 10, Output: out}
		}
		return x
	}
	p := func(v int64) *int64 { return &v }
	must(t, s.AddRequests(ctx, []store.RequestRecord{
		r(0, "a", 200, 1000, p(200), 100, true, false, "sse"),
		r(1, "b", 200, 3000, p(600), 300, true, false, "sse"),
		r(2, "c", 200, 2000, nil, 0, false, false, "http"),     // 没有用量，不进 TPS；进耗时
		r(3, "d", 502, 10, p(5), 10, true, false, "sse"),       // 失败不算
		r(4, "e", 200, 5, nil, 0, false, true, "sse"),          // 测试连接不算
		r(5, "f", 200, 1, nil, 0, false, false, ""),            // 本地数 token 没有 transport，不算
		r(65, "g", 200, 4000, p(800), 200, true, false, "sse"), // 第 1 段
	}))
	f := store.RequestFilter{From: at, To: at.Add(2 * time.Hour)}
	res, err := s.RequestMetrics(ctx, store.RequestMetricsQuery{RequestFilter: f, Origin: at, Step: time.Hour, By: store.DimPlatform})
	must(t, err)
	ms := res.Groups
	if len(ms) != 2 || res.Total == nil || res.Total.Duration.Samples != 4 || res.Total.TTFT.Samples != 3 ||
		res.Total.TPSAvg == nil || *res.Total.TPSAvg != 93.75 {
		t.Fatalf("应有两段（第 0 段 3 个成功请求，第 1 段 1 个）和总计：%+v total=%+v", ms, res.Total)
	}
	m := ms[0]
	if m.Slot != 0 || m.Group != "openai" || m.Duration.Samples != 3 || fmt.Sprint(*m.Duration.P50MS, " ", *m.Duration.P95MS) != "2000 2900" ||
		m.TTFT.Samples != 2 || fmt.Sprint(*m.TTFT.AvgMS, " ", *m.TTFT.P50MS, " ", *m.TTFT.P95MS) != "400 400 580" ||
		m.TPSAvg == nil || fmt.Sprintf("%.6f", *m.TPSAvg) != "125.000000" {
		t.Fatalf("第 0 段性能：%+v duration=%+v ttft=%+v tps=%v", m, m.Duration, m.TTFT, m.TPSAvg)
	}
	if g := ms[1]; g.Slot != 1 || g.Duration.Samples != 1 || g.TTFT.Samples != 1 || *g.TTFT.AvgMS != 800 || g.TPSAvg == nil || *g.TPSAvg != 62.5 {
		t.Fatalf("第 1 段性能：%+v", g)
	}
	got, err := s.Requests(ctx, store.RequestQuery{RequestFilter: f, Limit: 20})
	must(t, err)
	for _, x := range got {
		if x.RequestID == "a" && (x.FirstTokenMS == nil || *x.FirstTokenMS != 200) {
			t.Fatalf("首字耗时读回：%+v", x)
		}
		if x.RequestID == "c" && x.FirstTokenMS != nil {
			t.Fatalf("没记首字的读回应是 nil：%+v", x)
		}
	}
	res, err = s.RequestMetrics(ctx, store.RequestMetricsQuery{RequestFilter: f, By: store.DimModel})
	must(t, err)
	all := res.Groups
	if len(all) != 1 || all[0].Duration.Samples != 4 || all[0].TTFT.Samples != 3 || all[0].Group != "m1" ||
		res.Total == nil || res.Total.Duration.Samples != 4 {
		t.Fatalf("不分段：%+v total=%+v", all, res.Total)
	}
	// 速度的样本下限：输出 1 个 token、首字后不足 50ms 都不算速度样本，耗时/首字照算。
	must(t, s.AddRequests(ctx, []store.RequestRecord{
		r(130, "h", 200, 100, p(50), 1, true, false, "sse"),
		r(131, "i", 200, 149, p(100), 2, true, false, "sse"),
	}))
	f2 := store.RequestFilter{From: at.Add(120 * time.Minute), To: at.Add(180 * time.Minute)}
	res, err = s.RequestMetrics(ctx, store.RequestMetricsQuery{RequestFilter: f2})
	must(t, err)
	if res.Total == nil || res.Total.Duration.Samples != 2 || res.Total.TTFT.Samples != 2 || res.Total.TPSAvg != nil {
		t.Fatalf("速度边界样本：%+v", res.Total)
	}
}

// countsText 把分组计数写成“段/组/结局/状态码=次数”，排好序，最后是耗时合计和 token 合计。
func countsText(cs []store.RequestCount) string {
	var out []string
	var millis int64
	var tokens store.Tokens
	for _, c := range cs {
		out = append(out, fmt.Sprintf("%d/%s/%s/%d=%d", c.Slot, c.Group, c.Outcome, c.Status, c.N))
		millis += c.Millis
		tokens.Add(c.Tokens)
	}
	slices.Sort(out)
	return fmt.Sprint(strings.Join(out, " "), " 耗时 ", millis, " token ", tokens)
}

// users：加、读、列用户。
func users(t *testing.T, s store.Store) {
	must(t, s.AddUser(ctx, store.User{Name: "ann", Admin: true, Enabled: true, Note: "我", PasswordHash: "h1", PasswordAt: at, CreatedAt: at}))
	user(t, s, "abe") // 后加、名字排在前：查是按名字排，不是按加的先后
	if err := s.AddUser(ctx, store.User{Name: "abe"}); !errors.Is(err, store.ErrExists) {
		t.Fatalf("重名应返回 ErrExists：%v", err)
	}
	u, err := s.User(ctx, "ann")
	must(t, err)
	if !u.Admin || !u.Enabled || u.Note != "我" || u.PasswordHash != "h1" || !u.PasswordAt.Equal(at) || !u.CreatedAt.Equal(at) {
		t.Fatalf("读回不对：%+v", u)
	}
	if _, err := s.User(ctx, "nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的用户应返回 ErrNotFound：%v", err)
	}
	us, err := s.Users(ctx)
	must(t, err)
	if len(us) != 2 || us[0].Name != "abe" || us[1].Name != "ann" {
		t.Fatalf("应按名字排序：%+v", us)
	}
}

// userKicks：只改备注不动会话；停用、去掉管理员标记删掉全部会话；改没有的用户返回 ErrNotFound。
func userKicks(t *testing.T, s store.Store) {
	must(t, s.AddUser(ctx, store.User{Name: "ann", Admin: true, Enabled: true, PasswordHash: "h1"}))
	startSession(t, s, "s1", "ann")
	must(t, s.UpdateUser(ctx, "ann", store.UserChange{Note: new("改了")}))
	if n, _ := s.ActiveSessions(ctx, at); n["ann"] != 1 {
		t.Fatal("只改备注不该踢掉会话")
	}
	for name, ch := range map[string]store.UserChange{"停用": {Enabled: new(false)}, "去掉管理员": {Admin: new(false)}} {
		startSession(t, s, "s-"+name, "ann")
		must(t, s.UpdateUser(ctx, "ann", ch))
		if n, _ := s.ActiveSessions(ctx, at); n["ann"] != 0 {
			t.Fatalf("%s 以后会话应全删：%v", name, n)
		}
		must(t, s.UpdateUser(ctx, "ann", store.UserChange{Admin: new(true), Enabled: new(true)}))
	}
	if err := s.UpdateUser(ctx, "nobody", store.UserChange{}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("改没有的用户应返回 ErrNotFound：%v", err)
	}
}

// userDelete：删用户连 key 一起删；再删返回 ErrNotFound。
func userDelete(t *testing.T, s store.Store) {
	user(t, s, "bob")
	must(t, s.AddKey(ctx, store.Key{Name: "bob-laptop", SHA256: sha256.Sum256([]byte("b")), User: "bob"}))
	must(t, s.DeleteUser(ctx, "bob"))
	if ks, _ := s.Keys(ctx); len(ks) != 0 {
		t.Fatalf("删用户应连 key 一起删：%+v", ks)
	}
	if err := s.DeleteUser(ctx, "bob"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("再删一次应返回 ErrNotFound：%v", err)
	}
}

// startSession 给 user 建一个 1 小时后到期的会话，令牌是 sha256(token)。
func startSession(t *testing.T, s store.Store, token, user string) {
	t.Helper()
	must(t, s.StartSession(ctx, store.Session{SHA256: sha256.Sum256([]byte(token)), User: user, CreatedAt: at, ExpiresAt: at.Add(time.Hour)}))
}

// logins：输错计数，到次数上锁并清零。
func logins(t *testing.T, s store.Store) {
	must(t, s.AddUser(ctx, store.User{Name: "ann", Admin: true, Enabled: true, PasswordHash: "h1"}))
	for i := range 4 {
		until, err := s.LoginFailed(ctx, "ann", at, 5, 15*time.Minute)
		if err != nil || !until.IsZero() {
			t.Fatalf("第 %d 次输错不该锁：%v %v", i+1, until, err)
		}
	}
	until, err := s.LoginFailed(ctx, "ann", at, 5, 15*time.Minute)
	must(t, err)
	if u, _ := s.User(ctx, "ann"); !until.Equal(at.Add(15*time.Minute)) || !u.LockedUntil.Equal(until) || u.Failed != 0 {
		t.Fatalf("第 5 次应锁 15 分钟并清零：%v %+v", until, u)
	}
	if _, err := s.LoginFailed(ctx, "nobody", at, 5, time.Minute); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的用户应返回 ErrNotFound：%v", err)
	}
}

// sessions：登录成功清零错误次数并删掉过期的会话；会话按 sha256 取、删；改密码清锁、踢掉会话。
func sessions(t *testing.T, s store.Store) {
	must(t, s.AddUser(ctx, store.User{Name: "ann", Admin: true, Enabled: true, PasswordHash: "h1"}))
	old := store.Session{SHA256: sha256.Sum256([]byte("old")), User: "ann", CreatedAt: at.Add(-8 * 24 * time.Hour), ExpiresAt: at.Add(-time.Hour)}
	must(t, s.StartSession(ctx, old))
	_, _ = s.LoginFailed(ctx, "ann", at, 5, time.Minute)
	startSession(t, s, "new", "ann")
	if _, err := s.Session(ctx, old.SHA256); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("登录时应删掉过期的会话：%v", err)
	}
	got, err := s.Session(ctx, sha256.Sum256([]byte("new")))
	must(t, err)
	if got.User != "ann" || !got.ExpiresAt.Equal(at.Add(time.Hour)) || !got.CreatedAt.Equal(at) {
		t.Fatalf("会话读回不对：%+v", got)
	}
	if u, _ := s.User(ctx, "ann"); u.Failed != 0 {
		t.Fatalf("登录成功应清零错误次数：%+v", u)
	}
	must(t, s.DeleteSession(ctx, sha256.Sum256([]byte("new"))))
	must(t, s.DeleteSession(ctx, sha256.Sum256([]byte("new"))))
	startSession(t, s, "again", "ann")
	_, _ = s.LoginFailed(ctx, "ann", at, 1, time.Hour)
	must(t, s.SetPassword(ctx, "ann", "h2", at))
	u, _ := s.User(ctx, "ann")
	if n, _ := s.ActiveSessions(ctx, at); n["ann"] != 0 || u.PasswordHash != "h2" || !u.LockedUntil.IsZero() || u.Failed != 0 {
		t.Fatalf("改密码应清锁、踢掉会话：%v %+v", n, u)
	}
	if err := s.SetPassword(ctx, "nobody", "h", at); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("没有的用户应返回 ErrNotFound：%v", err)
	}
}

// oauthLogins：网页登录状态存进库、按 state 一次性取出；别的管理员来取不删；过期、重复取都拿不到；刚过期清掉。
func oauthLogins(t *testing.T, s store.Store) {
	l := store.OAuthLogin{State: "st-1", Platform: "p-a", Account: "ag01", Relogin: true, Verifier: "v1", User: "boss",
		Settings: `{"note":"n"}`, Proxy: "http://proxy", CreatedAt: at, ExpiresAt: at.Add(10 * time.Minute)}
	must(t, s.SaveOAuthLogin(ctx, l, at))
	got, forbidden, err := s.TakeOAuthLogin(ctx, "st-1", "other", at.Add(time.Second))
	must(t, err)
	if got == nil || !forbidden || got.State != "st-1" || got.Platform != "p-a" || !got.Relogin || got.Verifier != "v1" ||
		got.User != "boss" || got.Settings != l.Settings || got.Proxy != l.Proxy || !got.ExpiresAt.Equal(l.ExpiresAt) {
		t.Fatalf("别的管理员来取：%+v %v", got, forbidden)
	}
	got, forbidden, err = s.TakeOAuthLogin(ctx, "st-1", "boss", at.Add(2*time.Second))
	must(t, err)
	if got == nil || forbidden || got.State != "st-1" || got.User != "boss" {
		t.Fatalf("发起的管理员来取：%+v %v", got, forbidden)
	}
	if got, forbidden, err = s.TakeOAuthLogin(ctx, "st-1", "boss", at.Add(3*time.Second)); err != nil || got != nil || forbidden {
		t.Fatalf("再取一次应该没有：%+v %v %v", got, forbidden, err)
	}
	// Peek 不删行；不是发起人时 forbidden=true 且不删；Delete 删掉。
	must(t, s.SaveOAuthLogin(ctx, l, at))
	if got, forbidden, err := s.PeekOAuthLogin(ctx, "st-1", "other", at.Add(time.Second)); err != nil || got == nil || !forbidden {
		t.Fatalf("Peek 别的管理员：%+v %v %v", got, forbidden, err)
	}
	if got, forbidden, err := s.PeekOAuthLogin(ctx, "st-1", "boss", at.Add(time.Second)); err != nil || got == nil || forbidden || got.State != "st-1" {
		t.Fatalf("Peek 本人：%+v %v %v", got, forbidden, err)
	}
	if got, forbidden, err := s.PeekOAuthLogin(ctx, "st-1", "boss", at.Add(2*time.Second)); err != nil || got == nil || forbidden {
		t.Fatalf("Peek 不删行：%+v %v %v", got, forbidden, err)
	}
	must(t, s.DeleteOAuthLogin(ctx, "st-1"))
	if got, _, err := s.PeekOAuthLogin(ctx, "st-1", "boss", at.Add(2*time.Second)); err != nil || got != nil {
		t.Fatalf("Delete 后没有：%+v %v", got, err)
	}

	// 过期（expires_at == now 也算过期）；过期时就算不是本人也返回没有。
	l2 := l
	l2.State, l2.User, l2.ExpiresAt = "st-2", "boss", at
	must(t, s.SaveOAuthLogin(ctx, l2, at))
	if got, forbidden, err = s.TakeOAuthLogin(ctx, "st-2", "other", at); err != nil || got != nil || forbidden {
		t.Fatalf("过期时不算别的管理员：%+v %v %v", got, forbidden, err)
	}
	if got, forbidden, err = s.TakeOAuthLogin(ctx, "st-2", "boss", at); err != nil || got != nil || forbidden {
		t.Fatalf("到期边界算过期：%+v %v %v", got, forbidden, err)
	}

	// 同一个 state 再存会覆盖；两个人同时取只有一个拿得到。
	must(t, s.SaveOAuthLogin(ctx, l, at))
	type res struct {
		got       *store.OAuthLogin
		forbidden bool
		err       error
	}
	ch := make(chan res, 2)
	for range 2 {
		go func() {
			got, forbidden, err := s.TakeOAuthLogin(ctx, "st-1", "boss", at.Add(time.Second))
			ch <- res{got, forbidden, err}
		}()
	}
	n := 0
	for range 2 {
		r := <-ch
		must(t, r.err)
		if r.forbidden {
			t.Fatalf("本人取不该 403")
		}
		if r.got != nil {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("并发取同一个 state 应只有一个拿得到：%d", n)
	}
}

// 路由规则：阶段、目标原样存取，按 Position 排；默认值补上；写错的、模式重复的、不存在的报错且不加修订号；删、重排加修订号。
func routingRules(t *testing.T, s store.Store) {
	rules := func() []store.RoutingRule {
		t.Helper()
		rs, err := s.RoutingRules(ctx)
		must(t, err)
		return rs
	}
	if rs := rules(); rs == nil || len(rs) != 0 {
		t.Fatalf("没有规则时是空列表：%#v", rs)
	}
	rev, _ := s.Revision(ctx)
	r1 := &store.RoutingRule{Pattern: " deepseek-* ", Enabled: true, Position: 1, Note: "百炼优先",
		Strategy: store.RoutingWeightedRoundRobin, RebindOn: store.RoutingRebindNever, OnExhausted: store.RoutingFallbackAll,
		Stages: []store.RoutingStage{
			{Targets: []store.RoutingTarget{{Type: store.RoutingPlatform, TargetID: "bailian", Weight: 3}, {Type: store.RoutingAccount, TargetID: "mm01"}}},
			{Targets: []store.RoutingTarget{{Type: store.RoutingAccount, TargetID: "ds01"}}}}}
	must(t, s.SaveRoutingRule(ctx, r1))
	one := []store.RoutingStage{{Targets: []store.RoutingTarget{{Type: store.RoutingAccount, TargetID: "ds02", Weight: 1}}}}
	r2 := &store.RoutingRule{Pattern: "*", Position: 0, Stages: one}
	must(t, s.SaveRoutingRule(ctx, r2))
	if r1.ID == 0 || r2.ID == 0 || r1.UpdatedAt.IsZero() {
		t.Fatalf("新增规则要写回编号和时刻：%+v %+v", r1, r2)
	}
	if r1.Pattern != "deepseek-*" || r1.Stages[0].Targets[1].Weight != 1 || r2.OnExhausted != store.RoutingStop || r2.Strategy != "" || r2.RebindOn != "" {
		t.Fatalf("补默认值：%+v %+v", r1, r2)
	}
	if got, want := fmt.Sprintf("%+v", rules()), fmt.Sprintf("%+v", []store.RoutingRule{*r2, *r1}); got != want {
		t.Fatalf("读回：\n得 %s\n要 %s", got, want)
	}
	r1.Enabled, r1.Stages = false, one
	must(t, s.SaveRoutingRule(ctx, r1))
	if got := rules()[1]; got.Enabled || len(got.Stages) != 1 || got.Stages[0].Targets[0].TargetID != "ds02" {
		t.Fatalf("改写规则：%+v", got)
	}
	must(t, s.ReorderRoutingRules(ctx, []int64{r1.ID, r2.ID}))
	if got := rules(); got[0].ID != r1.ID || got[0].Position != 0 || got[1].ID != r2.ID || got[1].Position != 1 {
		t.Fatalf("重排后：%+v", got)
	}
	if now, _ := s.Revision(ctx); now != rev+4 {
		t.Fatalf("新增两条、改写、重排，修订号 %d，要 %d", now, rev+4)
	}
	rev += 4

	dup := &store.RoutingRule{Pattern: "*", Stages: one}
	if err := s.SaveRoutingRule(ctx, dup); !errors.Is(err, store.ErrExists) || dup.ID != 0 {
		t.Fatalf("模式重复：%v %+v", err, dup)
	}
	if err := s.SaveRoutingRule(ctx, &store.RoutingRule{ID: 999, Pattern: "x", Stages: one}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("改不存在的规则：%v", err)
	}
	if err := s.SaveRoutingRule(ctx, &store.RoutingRule{Pattern: "y"}); err == nil {
		t.Fatal("没有阶段的规则应报错")
	}
	for _, ids := range [][]int64{{r1.ID}, {r1.ID, r1.ID}, {r1.ID, 999}} {
		if err := s.ReorderRoutingRules(ctx, ids); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("重排的编号不对 %v：%v", ids, err)
		}
	}
	if got := rules(); got[0].ID != r1.ID || got[0].Position != 0 {
		t.Fatalf("重排失败不能留下改了一半的：%+v", got)
	}
	if now, _ := s.Revision(ctx); now != rev {
		t.Fatalf("失败的不加修订号：%d → %d", rev, now)
	}
	must(t, s.DeleteRoutingRule(ctx, r2.ID))
	if err := s.DeleteRoutingRule(ctx, r2.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("删不存在的规则：%v", err)
	}
	if got := rules(); len(got) != 1 || got[0].ID != r1.ID {
		t.Fatalf("删后剩：%+v", got)
	}
	if now, _ := s.Revision(ctx); now != rev+1 {
		t.Fatalf("删规则修订号加一：%d → %d", rev, now)
	}
}

// staleGeneration：号删了又加以后，带旧世代的停用、冷却、重置卡、套餐都不写到新号上；带新世代的照写，冷却读回带世代。
func staleGeneration(t *testing.T, s store.Store) {
	genOf := func() uint64 {
		as, err := s.Accounts(ctx)
		must(t, err)
		return as[0].Gen
	}
	add(t, s, "cx01", "up-a")
	old := genOf()
	must(t, s.DeleteAccount(ctx, "cx01"))
	add(t, s, "cx01", "up-a")
	cur := genOf()
	rev, err := s.Revision(ctx)
	must(t, err)

	write := func(gen uint64) (disable, cool error) {
		must(t, s.SaveUsage(ctx, []store.Usage{{Account: "cx01", Gen: gen, SeenAt: at, UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 25}}}))
		must(t, s.SaveCredits(ctx, []store.Credits{{Account: "cx01", Gen: gen, Balance: 5, HasBalance: true, BalanceAt: at}}))
		must(t, s.SavePlans(ctx, []store.Plan{{Account: "cx01", Gen: gen, Name: "Plus", SeenAt: at}}))
		cool = s.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Gen: gen, Until: at.Add(time.Hour), Reason: "disabled"})
		return s.DisableAccount(ctx, "cx01", gen, "disable: TOS_VIOLATION"), cool
	}
	read := func() string {
		as, err := s.Accounts(ctx)
		must(t, err)
		cs, err := s.Cooldowns(ctx, at)
		must(t, err)
		cr, err := s.Credits(ctx)
		must(t, err)
		ps, err := s.Plans(ctx)
		must(t, err)
		us, err := s.Usage(ctx)
		must(t, err)
		return fmt.Sprintf("启用 %v 原因 %q 冷却 %d 余额 %d 套餐 %d 用量 %d", as[0].Enabled, as[0].DisabledReason, len(cs), len(cr), len(ps), len(us))
	}
	disable, cool := write(old)
	if !errors.Is(disable, store.ErrNotFound) || !errors.Is(cool, store.ErrNotFound) {
		t.Fatalf("旧世代要回 ErrNotFound：停用 %v，冷却 %v", disable, cool)
	}
	if got, want := read(), `启用 true 原因 "" 冷却 0 余额 0 套餐 0 用量 0`; got != want {
		t.Fatalf("旧世代不能改新号：%s", got)
	}
	if r, _ := s.Revision(ctx); r != rev {
		t.Fatal("没停用时修订号不变")
	}
	disable, cool = write(cur)
	must(t, s.ClearCooldowns(ctx, "cx01", old))
	must(t, disable)
	must(t, cool)
	if got, want := read(), `启用 false 原因 "disable: TOS_VIOLATION" 冷却 1 余额 1 套餐 1 用量 1`; got != want {
		t.Fatalf("新世代照写：%s", got)
	}
	if cs, _ := s.Cooldowns(ctx, at); cs[0].Gen != cur {
		t.Fatalf("冷却读回要带世代 %d：%+v", cur, cs[0])
	}
	if r, _ := s.Revision(ctx); r != rev+1 {
		t.Fatal("停用修订号加一")
	}
}

// ClearCooldowns 删掉一个账号的账号级和全部模型级冷却，不动别的号。
func clearCooldowns(t *testing.T, s store.Store) {
	add(t, s, "cx01", "up-a")
	add(t, s, "cx02", "up-a")
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Until: at.Add(time.Hour), Reason: "manual"}))
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx01", Model: "m1", Until: at.Add(time.Hour), Reason: "model_missing"}))
	must(t, s.SaveCooldown(ctx, store.Cooldown{Account: "cx02", Until: at.Add(time.Hour), Reason: "manual"}))
	must(t, s.ClearCooldowns(ctx, "cx01", 0))
	cs, err := s.Cooldowns(ctx, at)
	if err != nil || len(cs) != 1 || cs[0].Account != "cx02" {
		t.Fatalf("清掉 cx01 的全部冷却后：%+v %v", cs, err)
	}
	must(t, s.ClearCooldowns(ctx, "not-there", 0))
}

func ptr(s string) *string { return &s }
