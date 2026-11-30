// Package claudecode 是内置的客户端插件 claude_code（Claude Code）：接 Claude Code 和 Anthropic SDK 这类发 Claude 格式（POST /v1/messages）的客户端。
// 约定见 rosetta/sdk/llm/reg（客户端插件）；默认值在 official.yaml，插件设置能改（地址、密钥位置、模型列表地址）。
package claudecode

import (
	_ "embed"

	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
)

// Plugin 是插件名。
const Plugin = "claude_code"

// ClaudeCodePlugin 是插件 claude_code 的元数据。
var ClaudeCodePlugin = reg.Plugin{Name: Plugin, Title: "Claude Code", Version: "1.0.0", Order: -30,
	Harnesses: []string{"claude_code"}}

// ClaudeCode 是客户端转换器的登记。
var ClaudeCode = reg.Client[Options]{Name: Plugin, Client: claude.Client{}, Defaults: Defaults, Plugin: Plugin}

// Options 是插件的选项：只有客户端插件都有的那几项（llm.ClientCommon）。
type Options struct {
	llm.ClientCommon `yaml:",inline"`
}

//go:embed official.yaml
var officialYAML []byte

// Defaults 是第 1 层默认值（official.yaml）。official.yaml 写错了编不进程序（测试查）。
func Defaults() Options {
	o, err := opt.Load(Options{}, officialYAML)
	if err != nil {
		panic(err)
	}
	return *o
}
