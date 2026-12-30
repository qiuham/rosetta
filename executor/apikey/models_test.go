package apikey

import (
	"testing"

	"rosetta/sdk/cred"
)

// 四个平台三个格式的模型清单地址：默认地址（和 conv/<平台> 的默认地址一致）和自定义地址都要对。
func TestModelsURL(t *testing.T) {
	for _, c := range []struct {
		platform, format, base, want string
	}{
		// MiniMax：chat/responses 的 /v1，claude 的 /anthropic。
		{"minimax", "chat", "https://api.minimax.cn/v1", "https://api.minimax.cn/v1/models"},
		{"minimax", "claude", "https://api.minimax.cn/anthropic", "https://api.minimax.cn/v1/models"},
		{"minimax", "responses", "https://api.minimax.cn/v1", "https://api.minimax.cn/v1/models"},
		// 智谱 Coding Plan：chat /api/coding/paas/v4，claude /api/anthropic，responses /api/v1。
		{"zai", "chat", "https://open.bigmodel.cn/api/coding/paas/v4", "https://open.bigmodel.cn/api/coding/paas/v4/models"},
		{"zai", "claude", "https://open.bigmodel.cn/api/anthropic", "https://open.bigmodel.cn/api/anthropic/v1/models"},
		{"zai", "responses", "https://open.bigmodel.cn/api/v1", "https://open.bigmodel.cn/api/v1/models"},
		// Kimi Code：chat/responses /coding/v1，claude /coding。
		{"moonshot", "chat", "https://api.kimi.com/coding/v1", "https://api.kimi.com/coding/v1/models"},
		{"moonshot", "claude", "https://api.kimi.com/coding", "https://api.kimi.com/coding/v1/models"},
		{"moonshot", "responses", "https://api.kimi.com/coding/v1", "https://api.kimi.com/coding/v1/models"},
		// 阿里云百炼 Token Plan：chat/responses compatible-mode/v1，claude /apps/anthropic。
		{"aliyun", "chat", "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/models"},
		{"aliyun", "claude", "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic", "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/models"},
		{"aliyun", "responses", "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/models"},
		// 自定义地址：按量计费百炼、Coding Plan 百炼、标准 Moonshot、国际站。
		{"aliyun", "chat", "https://dashscope.aliyuncs.com/compatible-mode/v1", "https://dashscope.aliyuncs.com/compatible-mode/v1/models"},
		{"aliyun", "claude", "https://coding.dashscope.aliyuncs.com/apps/anthropic", "https://coding.dashscope.aliyuncs.com/v1/models"},
		{"moonshot", "chat", "https://api.moonshot.cn/v1", "https://api.moonshot.cn/v1/models"},
		{"moonshot", "claude", "https://api.moonshot.ai/anthropic", "https://api.moonshot.ai/v1/models"},
		{"aliyun", "claude", "https://coding-intl.dashscope.aliyuncs.com/apps/anthropic", "https://coding-intl.dashscope.aliyuncs.com/v1/models"},
		{"minimax", "claude", "https://proxy.example/anthropic", "https://proxy.example/v1/models"},
		{"minimax", "claude", "https://proxy.example", "https://proxy.example/v1/models"},
		{"aliyun", "claude", "https://proxy.example/apps/anthropic", "https://proxy.example/compatible-mode/v1/models"},
		{"aliyun", "claude", "https://proxy.example", "https://proxy.example/v1/models"},
		{"zai", "chat", "https://open.bigmodel.cn/api/paas/v4", "https://open.bigmodel.cn/api/paas/v4/models"},
		{"minimax", "claude", "https://api.minimax.io/anthropic", "https://api.minimax.io/v1/models"},
	} {
		a := cred.Account{BaseURL: c.base, Format: c.format}
		if got := modelsURL(c.platform, a); got != c.want {
			t.Errorf("%s/%s %s：得 %s，要 %s", c.platform, c.format, c.base, got, c.want)
		}
	}
}
