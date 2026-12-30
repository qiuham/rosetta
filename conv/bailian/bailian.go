// Package bailian 是平台 bailian（阿里云百炼 / Model Studio）的登记：API key 账号，号上选格式。
// 三种格式都走 Authorization: Bearer，所以 claude 格式用 claude.Bearer。
//
//	bailian-chat       chat.Upstream      默认地址 Token Plan 北京：https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1
//	bailian-claude     claude.Bearer      默认地址 https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic
//	bailian-responses  responses.Upstream 默认地址同 chat
//
// 地址照阿里云官方文档（help.aliyun.com/zh/model-studio/base-url）：默认写的是 Token Plan 的入口。
// 按量计费是 https://dashscope.aliyuncs.com/compatible-mode/v1 和 /apps/anthropic，Coding Plan 是
// https://coding.dashscope.aliyuncs.com/v1 和 /apps/anthropic；不同套餐的 key 不通用，在号上或平台设置里改地址。
// 拉模型清单、凭据由执行器 executor/apikey 管。
package bailian

import (
	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
)

// PlatformName 是平台名。
const PlatformName = "bailian"

// 三个转换器的实现名（快照里节点的 Converter）。
const (
	NameChat      = "bailian-chat"
	NameClaude    = "bailian-claude"
	NameResponses = "bailian-responses"
)

// 默认地址（reg.Upstream.BaseURL，按格式）。
const (
	chatURL      = "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"
	claudeURL    = "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic"
	responsesURL = "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"
)

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。
var Platform = reg.Platform{Name: PlatformName, Title: "阿里云百炼", Order: 50, Icon: icon.Bailian, Color: "#1c54e3"}

// ChatDefaults 是 bailian-chat 第 1 层默认值。
func ChatDefaults() chat.Options { return chat.DefaultOptions() }

// ClaudeDefaults 是 bailian-claude 第 1 层默认值。
func ClaudeDefaults() claude.Options { return claude.DefaultOptions() }

// ResponsesDefaults 是 bailian-responses 第 1 层默认值。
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
