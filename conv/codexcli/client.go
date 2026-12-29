// Package codexcli 是客户端 codex_cli（Codex）的登记：接 Codex（CLI、App、IDE 插件）这类发 Responses 格式（POST /v1/responses）的客户端。
// 约定见 rosetta/sdk/llm/reg；默认值在 official.yaml，客户端设置（clients.codex_cli）能改。
package codexcli

import (
	_ "embed"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/llm/reg/icon"
	"rosetta/sdk/opt"
)

// Name 是客户端 ID。
const Name = "codex_cli"

// Codex 是客户端的登记。
var Codex = reg.Client[Options]{Name: Name, Title: "Codex", Order: -20, Icon: icon.OpenAI, IconDark: icon.OpenAIDark, Color: "#10b981",
	Client: responses.Client{}, Defaults: Defaults}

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
