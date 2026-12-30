package admin

import (
	"slices"
	"testing"

	"rosetta/account"
	"rosetta/config"
	"rosetta/store"
)

func TestOverridesIgnoreInheritedBaseURL(t *testing.T) {
	cfg := &config.Config{}
	types := []TypeDoc{{Kind: KindPlatform, Name: "aliyun", Formats: []string{"chat", "claude"},
		BaseURLs: map[string]string{"claude": "https://token-plan.example/apps/anthropic"},
		Presets:  []PresetDoc{{ID: "bailian_token_plan", Title: "百炼 Token Plan", BaseURLs: map[string]string{"claude": "https://token-plan.example/apps/anthropic"}}}}}
	s := store.AccountStatus{}
	s.Platform, s.Preset, s.Format, s.BaseURL, s.Auth = "aliyun", "bailian_token_plan", "claude", "https://token-plan.example/apps/anthropic/", account.AuthAPIKey
	if got := overrides(s, cfg, types); len(got) != 0 {
		t.Fatalf("和预设默认一样不该算自定义：%v", got)
	}
	s.BaseURL = "https://custom.example/apps/anthropic"
	if got := overrides(s, cfg, types); !slices.Equal(got, []string{"base_url"}) {
		t.Fatalf("自定义地址：%v", got)
	}
	cfg.Platforms = map[string]config.PlatformSettings{"aliyun": {HostSettings: config.HostSettings{BaseURLClaude: "https://proxy.example/apps/anthropic"}}}
	s.BaseURL = "https://proxy.example/apps/anthropic"
	if got := overrides(s, cfg, types); len(got) != 0 {
		t.Fatalf("和平台设置一样不该算自定义：%v", got)
	}
	// API Key 订阅号没查到上游套餐名时用产品预设名兜底。
	s.Billing = account.BillingSubscription
	if got := displayPlan(s, types); got != "百炼 Token Plan" {
		t.Fatalf("套餐名兜底：%q", got)
	}
	s.Plan.Name = "Pro"
	if got := displayPlan(s, types); got != "Pro" {
		t.Fatalf("上游套餐名优先：%q", got)
	}
}
