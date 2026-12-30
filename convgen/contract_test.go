package convgen_test

import (
	"slices"
	"strings"
	"testing"

	"rosetta/conv/aliyun"
	"rosetta/conv/anthropic"
	"rosetta/conv/antigravity"
	"rosetta/conv/antigravitycli"
	"rosetta/conv/claudecode"
	"rosetta/conv/codex"
	"rosetta/conv/codexcli"
	"rosetta/conv/deepseek"
	"rosetta/conv/minimax"
	"rosetta/conv/moonshot"
	"rosetta/conv/zai"
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
)

// 三个客户端的契约：ID、格式、对话入口、密钥位置、模型列表地址；对话入口互不冲突（从哪个入口进来就是哪个客户端）。
func TestClientContract(t *testing.T) {
	owner := map[string]string{}
	for _, c := range []struct {
		conv   reg.ClientConv
		id     string
		format llm.Format
		path   string
	}{
		{reg.OfClient(claudecode.ClaudeCode), "claude_code", llm.FormatClaude, "POST /v1/messages"},
		{reg.OfClient(codexcli.Codex), "codex_cli", llm.FormatResponses, "POST /v1/responses"},
		{reg.OfClient(antigravitycli.AntigravityCLI), "antigravity_cli", llm.FormatChat, "POST /v1/chat/completions"},
	} {
		if c.conv.Name != c.id || c.conv.Format != c.format || c.conv.Title == "" || !strings.Contains(c.conv.Icon, "<svg") {
			t.Errorf("%s 的登记：%s %s %q", c.id, c.conv.Name, c.conv.Format, c.conv.Title)
		}
		o, err := c.conv.Load()
		if err != nil {
			t.Fatal(err)
		}
		common := o.(interface{ ClientOptions() *llm.ClientCommon }).ClientOptions()
		if !slices.Contains(common.Paths, c.path) || len(common.KeyFrom) == 0 || !slices.Contains(common.ModelsPaths, "GET /v1/models") {
			t.Errorf("%s 的默认值：%+v", c.id, common)
		}
		for _, p := range common.Paths {
			if owner[p] != "" {
				t.Errorf("入口 %s：%s 和 %s 都占了", p, owner[p], c.id)
			}
			owner[p] = c.id
		}
	}
	if o := antigravity.Defaults(); o.RouteClient() != antigravitycli.Name {
		t.Errorf("路由键扩展给客户端 %s，要 %s", o.RouteClient(), antigravitycli.Name)
	}
}

// 四个 API key 平台都带了公司/品牌图标（黑色标志带深色主题的白色版本）。
func TestNewPlatformIcons(t *testing.T) {
	for _, p := range []struct {
		name, icon, dark string
	}{
		{"minimax", minimax.Platform.Icon, minimax.Platform.IconDark},
		{"zai", zai.Platform.Icon, zai.Platform.IconDark},
		{"moonshot", moonshot.Platform.Icon, moonshot.Platform.IconDark},
		{"aliyun", aliyun.Platform.Icon, aliyun.Platform.IconDark},
	} {
		if !strings.Contains(p.icon, "<svg") || !strings.Contains(p.icon, "<title>") {
			t.Errorf("%s 缺图标", p.name)
		}
		if (p.name == "zai" || p.name == "moonshot") && !strings.Contains(p.dark, `<svg`) {
			t.Errorf("%s 缺深色主题图标", p.name)
		}
	}
}

// 各转换器声明的能力：查额度发哪些请求、有没有重置卡、余额查询、替号发请求的值。
func TestAbilities(t *testing.T) {
	for _, c := range []struct {
		conv             reg.UpstreamConv
		platform         string
		probe            []string
		card, bal, acctd bool
	}{
		{reg.OfUpstream(anthropic.AnthropicSub), "anthropic", []string{llm.ClassPlanQuery, llm.ClassQuotaQuery}, true, false, true},
		{reg.OfUpstream(anthropic.AnthropicKey), "anthropic", nil, false, false, false},
		{reg.OfUpstream(codex.Codex), "openai", []string{llm.ClassCardQuery, llm.ClassQuotaQuery}, true, false, true},
		{reg.OfUpstream(antigravity.Antigravity), "google", []string{llm.ClassPlanQuery, llm.ClassQuotaQuery}, false, false, true},
		{reg.OfUpstream(deepseek.Claude), "deepseek", nil, false, true, false},
		{reg.OfUpstream(deepseek.Chat), "deepseek", nil, false, true, false},
		{reg.OfUpstream(deepseek.Responses), "deepseek", nil, false, true, false},
		{reg.OfUpstream(minimax.Chat), "minimax", nil, false, false, false},
		{reg.OfUpstream(minimax.Claude), "minimax", nil, false, false, false},
		{reg.OfUpstream(minimax.Responses), "minimax", nil, false, false, false},
		{reg.OfUpstream(zai.Chat), "zai", nil, false, false, false},
		{reg.OfUpstream(zai.Claude), "zai", nil, false, false, false},
		{reg.OfUpstream(zai.Responses), "zai", nil, false, false, false},
		{reg.OfUpstream(moonshot.Chat), "moonshot", nil, false, false, false},
		{reg.OfUpstream(moonshot.Claude), "moonshot", nil, false, false, false},
		{reg.OfUpstream(moonshot.Responses), "moonshot", nil, false, false, false},
		{reg.OfUpstream(aliyun.Chat), "aliyun", nil, false, false, false},
		{reg.OfUpstream(aliyun.Claude), "aliyun", nil, false, false, false},
		{reg.OfUpstream(aliyun.Responses), "aliyun", nil, false, false, false},
	} {
		o, err := c.conv.Load()
		if err != nil {
			t.Fatal(err)
		}
		_, bal := o.(llm.BalanceOptions)
		_, acct := o.(cred.AccountOptions)
		if c.conv.Platform != c.platform || !slices.Equal(c.conv.Probe, c.probe) || c.conv.ResetCard != c.card || bal != c.bal || acct != c.acctd {
			t.Errorf("%s：平台 %s，probe %v，重置卡 %v，余额 %v，替号发请求 %v", c.conv.Name, c.conv.Platform, c.conv.Probe, c.conv.ResetCard, bal, acct)
		}
	}
	if _, ok := any(&anthropic.SubOptions{}).(llm.AutoProbe); !ok {
		t.Error("anthropic-sub 要能自动补发额度探测")
	}
}
