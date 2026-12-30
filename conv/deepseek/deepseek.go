// Package deepseek 是平台 deepseek 的登记：
// 只有 API key 的 DeepSeek 号，号上选格式。三个转换器都是 SDK 格式包里的通用上游，本包只写平台登记和选项默认值：
//
//	deepseek-claude     claude.Upstream     默认地址 https://api.deepseek.com/anthropic（POST /v1/messages）
//	deepseek-chat       chat.Upstream       默认地址 https://api.deepseek.com（POST /chat/completions）
//	deepseek-responses  responses.Upstream  默认地址 https://api.deepseek.com（POST /responses）
//
// 地址照 DeepSeek 官方文档（api-docs.deepseek.com：OpenAI 格式 https://api.deepseek.com，Anthropic 格式
// https://api.deepseek.com/anthropic）和 sub2api 的平台目录（frontend/src/constants/platformCatalog.builtin.json 第 95 到 111 行，
// responses 地址同 chat）。余额查询（选项 balance）的默认值在 official.yaml。
// 号的凭据、模型清单、余额由执行器 executor/deepseek 管（Executor "deepseek"）。
package deepseek

import (
	_ "embed"

	"rosetta/sdk/format/chat"
	"rosetta/sdk/format/claude"
	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
	"rosetta/sdk/opt"
)

// PlatformName 是平台名。
const PlatformName = "deepseek"

// 三个转换器的实现名（快照里节点的 Converter）。
const (
	NameClaude    = "deepseek-claude"
	NameChat      = "deepseek-chat"
	NameResponses = "deepseek-responses"
)

// 默认地址（reg.Upstream.BaseURL，按格式）。
const (
	anthropicURL = "https://api.deepseek.com/anthropic"
	openaiURL    = "https://api.deepseek.com"
)

// Platform 是平台的登记（约定见 rosetta/sdk/llm/reg）。
var Platform = reg.Platform{Name: PlatformName, Title: "DeepSeek", Order: 10, Icon: icon.DeepSeek, Color: "#4d6bfe",
	Presets: []reg.Preset{
		{ID: "deepseek_api", Title: "DeepSeek API", Description: "DeepSeek 官方 API Key，按量计费",
			Modes:    []reg.PresetMode{{Auth: reg.APIKey, Billing: llm.BillingMetered}},
			BaseURLs: map[string]string{"claude": anthropicURL, "chat": openaiURL, "responses": openaiURL},
			Slots: []reg.CredentialSlot{reg.PrimarySlotOf(reg.APIKey, nil,
				reg.CapInference, reg.CapModels, reg.CapBalance)}},
	},
}

// ClaudeOptions 是 deepseek-claude 的选项：claude 格式的通用上游的选项，加余额查询。
type ClaudeOptions struct {
	claude.Options `yaml:",inline"`
	// Balance 是余额查询（v4-billing，sdk/llm/balance.go）。
	Balance llm.BalanceQuery `yaml:"balance" jsonschema:"title=余额查询,section=quota,order=30"`
}

// ChatOptions 是 deepseek-chat 的选项：chat 格式的通用上游的选项，加余额查询。
type ChatOptions struct {
	chat.Options `yaml:",inline"`
	Balance      llm.BalanceQuery `yaml:"balance" jsonschema:"title=余额查询,section=quota,order=30"`
}

// ResponsesOptions 是 deepseek-responses 的选项：responses 格式的通用上游的选项，加余额查询。
type ResponsesOptions struct {
	responses.Options `yaml:",inline"`
	Balance           llm.BalanceQuery `yaml:"balance" jsonschema:"title=余额查询,section=quota,order=30"`
}

// BalanceOptions 见 llm.BalanceOptions。
func (o *ClaudeOptions) BalanceOptions() *llm.BalanceQuery { return &o.Balance }

// BalanceOptions 见 llm.BalanceOptions。
func (o *ChatOptions) BalanceOptions() *llm.BalanceQuery { return &o.Balance }

// BalanceOptions 见 llm.BalanceOptions。
func (o *ResponsesOptions) BalanceOptions() *llm.BalanceQuery { return &o.Balance }

//go:embed official.yaml
var officialYAML []byte

// load 是 def（SDK 的标准值）叠上 official.yaml 的第 1 层默认值。official.yaml 写错了编不进程序。
func load[O any](def O) O {
	o, err := opt.Load(def, officialYAML)
	if err != nil {
		panic(err)
	}
	return *o
}

// ClaudeDefaults 是 deepseek-claude 第 1 层默认值。
func ClaudeDefaults() ClaudeOptions { return load(ClaudeOptions{Options: claude.DefaultOptions()}) }

// ChatDefaults 是 deepseek-chat 第 1 层默认值。
func ChatDefaults() ChatOptions { return load(ChatOptions{Options: chat.DefaultOptions()}) }

// ResponsesDefaults 是 deepseek-responses 第 1 层默认值。
func ResponsesDefaults() ResponsesOptions {
	return load(ResponsesOptions{Options: responses.DefaultOptions()})
}

// 三个转换器的登记（约定见 rosetta/sdk/llm/reg）。
var (
	Claude = reg.Upstream[ClaudeOptions]{Name: NameClaude, Converter: claude.Upstream{}, Defaults: ClaudeDefaults, Platform: PlatformName,
		Executor: PlatformName, Auth: reg.APIKey, Fixed: claude.Fixed, BaseURL: anthropicURL}
	Chat = reg.Upstream[ChatOptions]{Name: NameChat, Converter: chat.Upstream{}, Defaults: ChatDefaults, Platform: PlatformName,
		Executor: PlatformName, Auth: reg.APIKey, Fixed: chat.Fixed, BaseURL: openaiURL}
	Responses = reg.Upstream[ResponsesOptions]{Name: NameResponses, Converter: responses.Upstream{}, Defaults: ResponsesDefaults, Platform: PlatformName,
		Executor: PlatformName, Auth: reg.APIKey, Fixed: responses.Fixed, BaseURL: openaiURL}
)
