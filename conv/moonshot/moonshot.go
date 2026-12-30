// Package moonshot 是平台 moonshot（Moonshot AI / Kimi）的登记：产品预设是 Kimi Code 等入口，API key 账号，号上选格式。
// 三种格式都走 Authorization: Bearer，所以 claude 格式用 claude.Bearer。
//
//	moonshot-chat       chat.Upstream      默认地址 https://api.kimi.com/coding/v1（Kimi Code）
//	moonshot-claude     claude.Bearer      默认地址 https://api.kimi.com/coding（POST /coding/v1/messages）
//	moonshot-responses  responses.Upstream 默认地址 https://api.kimi.com/coding/v1
//
// 地址照 Kimi 官方文档（kimi.com/code/docs）：这是 Kimi Code 的入口。Moonshot 开放平台的地址是
// https://api.moonshot.cn/v1（Anthropic 是 /anthropic），国际站 api.moonshot.ai；两种 key 不通用，在号上或平台设置里改地址。
// 拉模型清单、凭据由执行器 executor/apikey 管。
package moonshot

import (
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
)

// PlatformName 是平台名。
const PlatformName = "moonshot"

// 三个转换器的实现名（快照里节点的 Converter）。
const (
	NameChat      = "moonshot-chat"
	NameClaude    = "moonshot-claude"
	NameResponses = "moonshot-responses"
)

// 默认地址（reg.Upstream.BaseURL，按格式）。
const (
	chatURL      = "https://api.kimi.com/coding/v1"
	claudeURL    = "https://api.kimi.com/coding"
	responsesURL = "https://api.kimi.com/coding/v1"
)

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。
var Platform = reg.Platform{Name: PlatformName, Title: "Moonshot", Order: 40, Icon: icon.Moonshot, IconDark: icon.MoonshotDark, Color: "#1783ff",
	Presets: []reg.Preset{
		{ID: "kimi_code", Title: "Kimi Code", Description: "Kimi Code 订阅套餐（api.kimi.com/coding）",
			Modes:     []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingSubscription}},
			BaseURLs:  map[string]string{"chat": chatURL, "claude": claudeURL, "responses": responsesURL},
			KeyPrefix: "sk-kimi-",
			Slots: []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, []int{llm.MinutesFiveHour, llm.MinutesMonth},
				reg.CapInference, reg.CapModels, reg.CapQuota, reg.CapPlan)}},
		{ID: "moonshot_api", Title: "Moonshot API", Description: "Moonshot 开放平台按量计费",
			Modes:    []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingMetered}},
			BaseURLs: map[string]string{"chat": "https://api.moonshot.cn/v1", "claude": "https://api.moonshot.cn/anthropic", "responses": "https://api.moonshot.cn/v1"},
			Slots:    []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels)},
		},
	},
	Quota: QuotaSource{},
}

// ChatDefaults 是 moonshot-chat 第 1 层默认值。
func ChatDefaults() chat.Options { return chat.DefaultOptions() }

// ClaudeDefaults 是 moonshot-claude 第 1 层默认值。
func ClaudeDefaults() claude.Options { return claude.DefaultOptions() }

// ResponsesDefaults 是 moonshot-responses 第 1 层默认值。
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
