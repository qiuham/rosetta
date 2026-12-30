// Package zai 是平台 zai（智谱 Z.ai）的登记：产品预设是 GLM Coding Plan 等入口，API key 账号，号上选格式。
// 三种格式都走 Authorization: Bearer，所以 claude 格式用 claude.Bearer。
//
//	zai-chat       chat.Upstream      默认地址 https://open.bigmodel.cn/api/coding/paas/v4（GLM Coding Plan）
//	zai-claude     claude.Bearer      默认地址 https://open.bigmodel.cn/api/anthropic
//	zai-responses  responses.Upstream 默认地址 https://open.bigmodel.cn/api/v1
//
// 地址照智谱官方文档（docs.bigmodel.cn/cn/coding-plan/quick-start）：这是 Coding Plan 的三个入口。
// 标准按量 API 的 OpenAI 兼容地址是 https://open.bigmodel.cn/api/paas/v4，国际站 z.ai 是 api.z.ai；
// 不同套餐的 key 不通用，在号上或平台设置里改地址。拉模型清单、凭据由执行器 executor/apikey 管。
package zai

import (
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
)

// PlatformName 是平台名。
const PlatformName = "zai"

// 三个转换器的实现名（快照里节点的 Converter）。
const (
	NameChat      = "zai-chat"
	NameClaude    = "zai-claude"
	NameResponses = "zai-responses"
)

// 默认地址（reg.Upstream.BaseURL，按格式）。
const (
	chatURL      = "https://open.bigmodel.cn/api/coding/paas/v4"
	claudeURL    = "https://open.bigmodel.cn/api/anthropic"
	responsesURL = "https://open.bigmodel.cn/api/v1"
)

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。
var Platform = reg.Platform{Name: PlatformName, Title: "Z.ai", Order: 30, Icon: icon.Zai, IconDark: icon.ZaiDark, Color: "#3859ff",
	Presets: []reg.Preset{
		{ID: "glm_coding_plan", Title: "GLM Coding Plan", Description: "智谱 GLM Coding Plan，使用套餐 API Key",
			Modes:    []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingSubscription}},
			BaseURLs: map[string]string{"chat": chatURL, "claude": claudeURL, "responses": responsesURL},
			Slots: []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, []int{llm.MinutesFiveHour, llm.MinutesWeek},
				reg.CapInference, reg.CapModels, reg.CapQuota, reg.CapPlan, reg.CapSubscriptionUntil)}},
		{ID: "zai_api", Title: "Z.ai API", Description: "Z.ai 开放平台按量计费 API Key",
			Modes: []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingMetered}},
			BaseURLs: map[string]string{"chat": "https://open.bigmodel.cn/api/paas/v4", "claude": "https://open.bigmodel.cn/api/anthropic",
				"responses": "https://open.bigmodel.cn/api/v1"},
			Slots: []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels)}},
	},
	Quota: QuotaSource{},
}

// ChatDefaults 是 zai-chat 第 1 层默认值。
func ChatDefaults() chat.Options { return chat.DefaultOptions() }

// ClaudeDefaults 是 zai-claude 第 1 层默认值。
func ClaudeDefaults() claude.Options { return claude.DefaultOptions() }

// ResponsesDefaults 是 zai-responses 第 1 层默认值。
func ResponsesDefaults() responses.Options { return responses.DefaultOptions() }

// 三个转换器的登记（约定见 rosetta/sdk/llm/reg）。
var (
	Chat = reg.Upstream[chat.Options]{Name: NameChat, Converter: chat.Upstream{}, Defaults: ChatDefaults, Platform: PlatformName,
		Executor: "apikey", Auth: reg.APIKey, Fixed: chat.Fixed, BaseURL: chatURL}
	Claude = reg.Upstream[claude.Options]{Name: NameClaude, Converter: claude.Bearer{}, Defaults: ClaudeDefaults, Platform: PlatformName,
		Executor: "apikey", Auth: reg.APIKey, Fixed: claude.Fixed, BaseURL: claudeURL}
	Responses = reg.Upstream[responses.Options]{Name: NameResponses, Converter: responses.Upstream{}, Defaults: ResponsesDefaults, Platform: PlatformName,
		Executor: "apikey", Auth: reg.APIKey, Fixed: responses.Fixed, BaseURL: responsesURL}
)
