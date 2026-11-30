// Package codexcli 是内置的客户端插件 codex_cli（Codex）：接 Codex（CLI、App、IDE 插件）这类发 Responses 格式（POST /v1/responses）的客户端。
// 约定见 rosetta/sdk/llm/reg（客户端插件）；默认值在 official.yaml，插件设置能改（地址、密钥位置、模型列表地址）。
package codexcli

import (
	_ "embed"

	"rosetta/sdk/format/responses"
	"rosetta/sdk/llm"
	"rosetta/sdk/llm/reg"
	"rosetta/sdk/opt"
)

// Plugin 是插件名。
const Plugin = "codex_cli"

// CodexPlugin 是插件 codex_cli 的元数据。
var CodexPlugin = reg.Plugin{Name: Plugin, Title: "Codex", Version: "1.0.0", Order: -20,
	Harnesses: []string{"codex"}}

// Codex 是客户端转换器的登记。
var Codex = reg.Client[Options]{Name: Plugin, Client: responses.Client{}, Defaults: Defaults, Plugin: Plugin}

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
