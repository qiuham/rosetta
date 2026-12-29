// Package antigravitycli 是客户端 antigravity_cli（Antigravity CLI）的登记：接 Antigravity CLI（agy）网关模式（wireProtocol=openai）发的 Chat Completions 格式（POST /v1/chat/completions）。
// 约定见 rosetta/sdk/llm/reg；默认值在 official.yaml，客户端设置（clients.antigravity_cli）能改。
package antigravitycli

import (
	_ "embed"

	"rosetta/sdk/format/chat"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
	"rosetta/sdk/opt"
)

// Name 是客户端 ID。
const Name = "antigravity_cli"

// AntigravityCLI 是客户端的登记。
var AntigravityCLI = reg.Client[Options]{Name: Name, Title: "Antigravity CLI", Order: -10, Icon: icon.Antigravity, Color: "#a855f7",
	DefaultModels: true, Client: chat.Client{}, Defaults: Defaults}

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
