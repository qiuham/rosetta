// Package zhipu 是平台 zhipu（智谱 GLM）的登记：API key 账号，号上选格式。
// 三种格式都走 Authorization: Bearer，所以 claude 格式用 claude.Bearer。
//
//	zhipu-chat       chat.Upstream      默认地址 https://open.bigmodel.cn/api/coding/paas/v4（GLM Coding Plan）
//	zhipu-claude     claude.Bearer      默认地址 https://open.bigmodel.cn/api/anthropic
//	zhipu-responses  responses.Upstream 默认地址 https://open.bigmodel.cn/api/v1
//
// 地址照智谱官方文档（docs.bigmodel.cn/cn/coding-plan/quick-start）：这是 Coding Plan 的三个入口。
// 标准按量 API 的 OpenAI 兼容地址是 https://open.bigmodel.cn/api/paas/v4，国际站 z.ai 是 api.z.ai；
// 不同套餐的 key 不通用，在号上或平台设置里改地址。拉模型清单、凭据由执行器 executor/apikey 管。
package zhipu

import (
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
)

// PlatformName 是平台名。
const PlatformName = "zhipu"

// 三个转换器的实现名（快照里节点的 Converter）。
const (
	NameChat      = "zhipu-chat"
	NameClaude    = "zhipu-claude"
	NameResponses = "zhipu-responses"
)

// 默认地址（reg.Upstream.BaseURL，按格式）。
const (
	chatURL      = "https://open.bigmodel.cn/api/coding/paas/v4"
	claudeURL    = "https://open.bigmodel.cn/api/anthropic"
	responsesURL = "https://open.bigmodel.cn/api/v1"
)

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。
var Platform = reg.Platform{Name: PlatformName, Title: "智谱 GLM", Order: 30, Icon: icon.Zhipu, Color: "#3859ff"}

// ChatDefaults 是 zhipu-chat 第 1 层默认值。
func ChatDefaults() chat.Options { return chat.DefaultOptions() }

// ClaudeDefaults 是 zhipu-claude 第 1 层默认值。
func ClaudeDefaults() claude.Options { return claude.DefaultOptions() }

// ResponsesDefaults 是 zhipu-responses 第 1 层默认值。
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
