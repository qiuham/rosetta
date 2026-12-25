// Package harness 是客户端目录（用户 11-30 定，和平台目录 platform 对称）：框架预置的一张表，每个客户端（harness）只有
// 名称、图标、颜色和认它的 User-Agent 前缀，不带行为（怎么接归客户端插件）。客户端插件声明适用哪些客户端（reg.Plugin.Harnesses）；
// 目录里没有的由上传的插件带来（reg.Plugin.NewHarnesses），装上以后加进目录（app 合目录）。
//
// 用处：插件页显示客户端插件接哪些客户端；请求记录记是哪个客户端发的；“使用密钥”按客户端给配置写法。
package harness

import (
	"rosetta/platform"
	"rosetta/sdk/llm/reg"
)

// Catalog 是预置的客户端，按网页上的先后。只读。图标借平台目录里同一家的（没有的空着，网页显示第一个字）。
// User-Agent 前缀：Claude Code 照 conv/anthropic/official.yaml 的 user_agent（claude-cli/{version}）；Codex 照
// conv/codex/official.yaml（User-Agent 以 originator 开头：codex_exec、codex-tui、codex_cli_rs、codex_vscode……）；
// Gemini CLI（GeminiCLI/{version}）、OpenCode（opencode/{version}）是推断，没核实；agy 照 1.6.4 网关模式（antigravity/cli/{version} ...）；Cursor、pi 的不知道，先不写（插件只适用它一个时照样认）。
var Catalog = withIcons([]reg.Harness{
	{Name: "claude_code", Title: "Claude Code", Color: "#d97757", UserAgents: []string{"claude-cli/"}},
	{Name: "codex", Title: "Codex", Color: "#10b981", UserAgents: []string{"codex"}},
	{Name: "gemini_cli", Title: "Gemini CLI", Color: "#4285f4", UserAgents: []string{"geminicli/"}},
	{Name: "agy", Title: "agy", Color: "#a855f7", UserAgents: []string{"antigravity/cli/"}},
	{Name: "cursor", Title: "Cursor", Color: "#000000"},
	{Name: "opencode", Title: "OpenCode", Color: "#6b7280", UserAgents: []string{"opencode/"}},
	{Name: "pi", Title: "pi", Color: "#0ea5e9"},
})

// withIcons 给客户端填上平台目录里同一家的图标：Claude Code 用 Anthropic 的，Codex 用 OpenAI 的，agy 用 Antigravity 的。
func withIcons(hs []reg.Harness) []reg.Harness {
	same := map[string]string{"claude_code": "anthropic", "codex": "openai", "agy": "antigravity"}
	for i := range hs {
		for _, p := range platform.Catalog {
			if p.Name == same[hs[i].Name] {
				hs[i].Icon, hs[i].IconDark = p.Icon, p.IconDark
			}
		}
	}
	return hs
}
