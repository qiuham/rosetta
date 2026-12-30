// Package minimax 是平台 minimax（MiniMax）的登记：API key 账号，号上选格式。
// 三种格式都走 Authorization: Bearer，所以 claude 格式用 claude.Bearer。
//
//	minimax-chat       chat.Upstream      默认地址 https://api.minimax.cn/v1（POST /v1/chat/completions）
//	minimax-claude     claude.Bearer      默认地址 https://api.minimax.cn/anthropic（POST /anthropic/v1/messages）
//	minimax-responses  responses.Upstream 默认地址 https://api.minimax.cn/v1（POST /v1/responses）
//
// 地址照 MiniMax 官方文档（platform.minimax.cn/docs/guides/text-generation、api-reference/text-anthropic-api）：
// 国内站 https://api.minimax.cn，Anthropic 兼容在 /anthropic；国际站是 api.minimax.io。
// 号上、平台设置里可以改地址（例如换成按量计费或国际站）。拉模型清单、凭据由执行器 executor/apikey 管。
package minimax

import (
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
)

// PlatformName 是平台名。
const PlatformName = "minimax"

// 三个转换器的实现名（快照里节点的 Converter）。
const (
	NameChat      = "minimax-chat"
	NameClaude    = "minimax-claude"
	NameResponses = "minimax-responses"
)

// 默认地址（reg.Upstream.BaseURL，按格式）。
const (
	chatURL      = "https://api.minimax.cn/v1"
	claudeURL    = "https://api.minimax.cn/anthropic"
	responsesURL = "https://api.minimax.cn/v1"
)

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。
var Platform = reg.Platform{Name: PlatformName, Title: "MiniMax", Order: 20, Icon: icon.MiniMax, Color: "#e2167e",
	Presets: []reg.Preset{
		{ID: "minimax_token_plan", Title: "MiniMax Token Plan", Description: "MiniMax 订阅套餐（Token Plan / Coding Plan），使用套餐 API Key",
			Modes:    []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingSubscription}},
			BaseURLs: map[string]string{"chat": chatURL, "claude": claudeURL, "responses": responsesURL},
			Slots: []reg.CredentialSlot{
				reg.PrimarySlotOf(reg.APIKey, []int{llm.MinutesFiveHour, llm.MinutesWeek},
					reg.CapInference, reg.CapModels, reg.CapQuota),
				{ID: "minimax_oauth", Title: "MiniMax OAuth", Kind: reg.OAuth, Flow: reg.FlowDevice,
					Capabilities: []string{reg.CapPlan, reg.CapSubscriptionUntil}, Purpose: "查询 MiniMax Token Plan 套餐等级和到期日"},
			}},
		{ID: "minimax_api", Title: "MiniMax API", Description: "MiniMax 开放平台按量计费 API Key",
			Modes:    []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingMetered}},
			BaseURLs: map[string]string{"chat": chatURL, "claude": claudeURL, "responses": responsesURL},
			Slots:    []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil, reg.CapInference, reg.CapModels)}},
	},
	Quota: QuotaSource{},
}

// ChatDefaults 是 minimax-chat 第 1 层默认值。
func ChatDefaults() chat.Options { return chat.DefaultOptions() }

// ClaudeDefaults 是 minimax-claude 第 1 层默认值。
func ClaudeDefaults() claude.Options { return claude.DefaultOptions() }

// ResponsesDefaults 是 minimax-responses 第 1 层默认值。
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
