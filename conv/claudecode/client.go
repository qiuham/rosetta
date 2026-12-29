// Package claudecode 是客户端 claude_code（Claude Code）的登记：接 Claude Code 和 Anthropic SDK 这类发 Claude 格式（POST /v1/messages）的客户端。
// 约定见 rosetta/sdk/llm/reg；默认值在 official.yaml，客户端设置（clients.claude_code）能改。
package claudecode

import (
	_ "embed"

	"rosetta/sdk/format/claude"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
	"rosetta/sdk/opt"
)

// Name 是客户端 ID。
const Name = "claude_code"

// ClaudeCode 是客户端的登记。
var ClaudeCode = reg.Client[Options]{Name: Name, Title: "Claude Code", Order: -30, Icon: icon.Claude, Color: "#d97757",
	Client: claude.Client{}, Defaults: Defaults}

// Options 是客户端的选项：只有客户端都有的那几项（llm.ClientCommon）。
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
