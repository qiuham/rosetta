package app

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"rosetta/account"
	"rosetta/config"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/store"
	"rosetta/store/sqlite"
)

// 产品预设补默认值、校验认证+计费组合；地址优先级：号自己 > 平台设置 > 预设默认 > 平台转换器默认。
func TestNormalizeAndResolvePreset(t *testing.T) {
	a := account.Account{Platform: "aliyun", Auth: account.AuthAPIKey, Format: "claude"}
	if ps := normalizeAccount(&a, true); len(ps) != 0 {
		t.Fatalf("归一化：%+v", ps)
	}
	if a.Preset != "bailian_token_plan" || a.Billing != account.BillingSubscription {
		t.Fatalf("默认预设：%+v", a)
	}
	b := account.Account{Platform: "aliyun", Auth: account.AuthAPIKey, Preset: "bailian_api"}
	if ps := normalizeAccount(&b, true); len(ps) != 0 || b.Billing != account.BillingMetered {
		t.Fatalf("按量预设：%+v %+v", b, ps)
	}
	c := account.Account{Platform: "aliyun", Auth: account.AuthAPIKey, Preset: "bailian_token_plan", Billing: account.BillingMetered}
	if ps := normalizeAccount(&c, true); len(ps) == 0 || ps[0].Field != "billing" {
		t.Fatalf("非法组合应报 billing：%+v", ps)
	}
	d := account.Account{Platform: "anthropic", Auth: account.AuthOAuth, Billing: account.BillingMetered}
	if ps := normalizeAccount(&d, true); len(ps) == 0 || ps[0].Field != "billing" {
		t.Fatalf("OAuth 只能订阅：%+v", ps)
	}
	if ps := normalizeAccount(&account.Account{Platform: "deepseek", Auth: account.AuthAPIKey, Format: "claude", Billing: account.BillingSubscription}, false); len(ps) == 0 || ps[0].Field != "billing" {
		t.Fatalf("无预设 API Key 不能订阅：%+v", ps)
	}
	e := account.Account{Platform: "anthropic", Auth: account.AuthAPIKey}
	if ps := normalizeAccount(&e, true); len(ps) != 0 || e.Preset != "anthropic_api" || e.Billing != account.BillingMetered {
		t.Fatalf("anthropic apikey 默认按量：%+v %+v", e, ps)
	}
	// MiniMax 订阅和按量默认地址一样：没写预设时不能按登记顺序猜成订阅。
	m := account.Account{Platform: "minimax", Auth: account.AuthAPIKey, Format: "claude"}
	if ps := normalizeAccount(&m, true); len(ps) != 0 || m.Preset != "minimax_api" || m.Billing != account.BillingMetered {
		t.Fatalf("minimax 没写预设默认按量：%+v %+v", m, ps)
	}
	// 预设默认地址；平台设置盖过预设。
	x := account.Account{Platform: "aliyun", Preset: "bailian_token_plan", Format: "claude"}
	if got := resolved(&config.Config{}, x).BaseURL; got != "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic" {
		t.Fatalf("预设默认地址：%s", got)
	}
	cfg := &config.Config{Platforms: map[string]config.PlatformSettings{"aliyun": {HostSettings: config.HostSettings{BaseURLClaude: "https://proxy.example/apps/anthropic"}}}}
	if got := resolved(cfg, x).BaseURL; got != "https://proxy.example/apps/anthropic" {
		t.Fatalf("平台设置优先于预设：%s", got)
	}
	x.BaseURL = "https://explicit.example/apps/anthropic"
	if got := resolved(cfg, x).BaseURL; got != "https://explicit.example/apps/anthropic" {
		t.Fatalf("号地址最高：%s", got)
	}
}

// 显式“不使用预设”（preset 空串）不能被按地址自动补回；改计费方式时旧的额度快照要作废。
func TestExplicitEmptyPresetCheckChange(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "p.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	cfg := &config.Config{}
	base := "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic"
	a := store.Account{ID: "b1", Platform: "aliyun", Auth: account.AuthAPIKey, Format: "claude", BaseURL: base,
		Preset: "bailian_token_plan", Billing: account.BillingSubscription}
	if err := AddAccount(ctx, st, cfg, a, store.Credential{AccessToken: "k1", State: store.StateOK}, true); err != nil {
		t.Fatal(err)
	}
	badSlot := "ghost"
	if ps, err := CheckChange(ctx, st, cfg, "b1", store.AccountChange{InferenceSlot: &badSlot}); err != nil || len(ps) == 0 || ps[0].Field != "inference_slot" {
		t.Fatalf("非法推理槽位检查：%+v %v", ps, err)
	}
	if err := UpdateAccount(ctx, st, cfg, "b1", store.AccountChange{InferenceSlot: &badSlot}); err == nil {
		t.Fatal("非法推理槽位不能写进库")
	}
	empty := ""
	if ps, err := CheckChange(ctx, st, cfg, "b1", store.AccountChange{Preset: &empty}); err != nil || len(ps) != 0 {
		t.Fatalf("改空预设检查：%+v %v", ps, err)
	}
	accts, _ := st.Accounts(ctx)
	if err := st.ReplaceQuota(ctx, store.QuotaSnapshot{Account: "b1", Gen: accts[0].Gen, SourceSlot: "aliyun_oauth",
		Usage:  []store.Usage{{Gen: accts[0].Gen, Account: "b1", UsageWindow: store.UsageWindow{Minutes: 300, UsedPercent: 10}, SeenAt: time.Now()}},
		SeenAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := st.SavePlans(ctx, []store.Plan{{Account: "b1", Gen: accts[0].Gen, Name: "Token Plan", SeenAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	if err := UpdateAccount(ctx, st, cfg, "b1", store.AccountChange{Preset: &empty}); err != nil {
		t.Fatal(err)
	}
	accts, _ = st.Accounts(ctx)
	if accts[0].Preset != "" || accts[0].Billing != account.BillingMetered {
		t.Fatalf("显式空预设要清回按量：%+v", accts[0])
	}
	if us, _ := st.Usage(ctx); len(us) != 0 {
		t.Fatalf("换预设要清额度：%+v", us)
	}
	if ps, _ := st.Plans(ctx); len(ps) != 0 {
		t.Fatalf("换预设要清套餐名：%+v", ps)
	}
	// 换成按量预设：billing 跟着推导成 metered。
	api := "bailian_api"
	if ps, err := CheckChange(ctx, st, cfg, "b1", store.AccountChange{Preset: &api}); err != nil || len(ps) != 0 {
		t.Fatalf("换按量预设检查应按新预设推 billing：%+v %v", ps, err)
	}
	if err := UpdateAccount(ctx, st, cfg, "b1", store.AccountChange{Preset: &api}); err != nil {
		t.Fatal(err)
	}
	accts, _ = st.Accounts(ctx)
	if accts[0].Preset != "bailian_api" || accts[0].Billing != account.BillingMetered {
		t.Fatalf("换预设：%+v", accts[0])
	}
}

// 槽位校验：推理槽位的 kind 必须覆盖预设所有认证方式；非推理 API Key 槽位不能声明。
func TestValidatePresetSlots(t *testing.T) {
	good := reg.Preset{ID: "p", Modes: []reg.PresetMode{{Auth: reg.OAuth, Billing: llm.BillingSubscription}},
		Slots: []reg.CredentialSlot{reg.OAuthSlot(nil, reg.CapInference, reg.CapModels)}}
	if err := validatePresetSlots(good); err != nil {
		t.Fatalf("合法预设：%v", err)
	}
	badKey := reg.Preset{ID: "p", Modes: []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingMetered}},
		Slots: []reg.CredentialSlot{reg.APIKeySlot(nil, reg.CapInference, reg.CapModels),
			{ID: "extra", Title: "Extra", Kind: reg.APIKey, Flow: reg.FlowAPIKey}}}
	if err := validatePresetSlots(badKey); err == nil {
		t.Fatal("非推理 API Key 槽位应拒绝")
	}
	mixed := good
	mixed.Modes = []reg.PresetMode{{Auth: reg.OAuth, Billing: llm.BillingSubscription}, {Auth: reg.APIKey, Billing: llm.BillingMetered}}
	if err := validatePresetSlots(mixed); err == nil {
		t.Fatal("预设混合认证方式应拒绝")
	}
}
