// Package aliyun 是平台 aliyun（阿里云）的登记：产品预设是阿里云百炼等入口，API key 账号，号上选格式。
// 三种格式都走 Authorization: Bearer，所以 claude 格式用 claude.Bearer。
//
//	aliyun-chat       chat.Upstream      默认地址 Token Plan 北京：https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1
//	aliyun-claude     claude.Bearer      默认地址 https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic
//	aliyun-responses  responses.Upstream 默认地址同 chat
//
// 地址照阿里云官方文档（help.aliyun.com/zh/model-studio/base-url）：默认写的是 Token Plan 的入口。
// 按量计费是 https://dashscope.aliyuncs.com/compatible-mode/v1 和 /apps/anthropic，Coding Plan 是
// https://coding.dashscope.aliyuncs.com/v1 和 /apps/anthropic；不同套餐的 key 不通用，在号上或平台设置里改地址。
// 拉模型清单、凭据由执行器 executor/apikey 管。
package aliyun

import (
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
)

// PlatformName 是平台名。
const PlatformName = "aliyun"

// 三个转换器的实现名（快照里节点的 Converter）。
const (
	NameChat      = "aliyun-chat"
	NameClaude    = "aliyun-claude"
	NameResponses = "aliyun-responses"
)

// 默认地址（reg.Upstream.BaseURL，按格式）。
const (
	chatURL      = "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"
	claudeURL    = "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic"
	responsesURL = "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"
)

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。
var Platform = reg.Platform{Name: PlatformName, Title: "阿里云", Order: 50, Icon: icon.AlibabaCloud, Color: "#ff6a00",
	Presets: []reg.Preset{
		{ID: "bailian_token_plan", Title: "百炼 Token Plan", Description: "阿里云百炼 Token Plan（个人/团队），套餐 API Key；额度查询需授权阿里云 OAuth",
			Modes:     []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingSubscription}},
			BaseURLs:  map[string]string{"chat": chatURL, "claude": claudeURL, "responses": responsesURL},
			KeyPrefix: "sk-sp-",
			Slots: []reg.CredentialSlot{
				reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels),
				{ID: "aliyun_oauth", Title: "阿里云 OAuth", Kind: reg.OAuth, Flow: reg.FlowRedirect,
					Capabilities:   []string{reg.CapQuota, reg.CapPlan, reg.CapSubscriptionUntil},
					DefaultWindows: []int{llm.MinutesFiveHour, llm.MinutesWeek}, Purpose: "查询百炼 Token Plan 额度和套餐"},
			}},
		{ID: "bailian_api", Title: "百炼 API", Description: "阿里云百炼按量计费（DashScope）",
			Modes:    []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingMetered}},
			BaseURLs: map[string]string{"chat": "https://dashscope.aliyuncs.com/compatible-mode/v1", "claude": "https://dashscope.aliyuncs.com/apps/anthropic", "responses": "https://dashscope.aliyuncs.com/compatible-mode/v1"},
			Slots:    []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels)},
		},
		{ID: "qianwen_token_plan", Title: "千问 Token Plan", Description: "千问 AI 平台 Token Plan（qianwenaiapi.com）",
			Modes:     []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingSubscription}},
			BaseURLs:  map[string]string{"chat": "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1", "claude": "https://token-plan.maas.qianwenaiapi.com/apps/anthropic", "responses": "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1"},
			KeyPrefix: "sk-sp-",
			Slots:     []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels)},
		},
		{ID: "qwencloud_token_plan", Title: "Qwen Cloud Token Plan", Description: "Qwen Cloud Token Plan（国际站）",
			Modes:     []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingSubscription}},
			BaseURLs:  map[string]string{"chat": "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1", "claude": "https://token-plan.maas.qwencloudapi.com/apps/anthropic", "responses": "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1"},
			KeyPrefix: "sk-sp-",
			Slots:     []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels)},
		},
	},
	Quota: QuotaSource{},
}

// ChatDefaults 是 aliyun-chat 第 1 层默认值。
func ChatDefaults() chat.Options { return chat.DefaultOptions() }

// ClaudeDefaults 是 aliyun-claude 第 1 层默认值。
func ClaudeDefaults() claude.Options { return claude.DefaultOptions() }

// ResponsesDefaults 是 aliyun-responses 第 1 层默认值。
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
