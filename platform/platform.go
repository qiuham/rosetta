// Package platform 是平台目录（暂定名，用户 11-27 定）：框架预置的一张表，每个平台只有名称、图标、颜色，不带行为
// （默认地址、余额查询归插件）。插件只声明适用哪些平台（reg.Plugin.Platforms 写平台名）；目录里没有的平台由上传的插件带来
// （reg.Plugin.NewPlatforms），装上以后加进目录（app 合目录）。
//
// 添加账号第 1 步列目录里的全部平台：有插件适用的能点，没有的灰色显示“暂无插件”（例 Kimi）。
package platform

import (
	_ "embed"

	"rosetta/sdk/llm/reg"
)

// 图标的出处和许可见 icons-license.txt。
// 颜色：Anthropic 橙色、OpenAI 绿色、Antigravity 紫色照 sub2api（frontend/src/components/admin/channel/types.ts 第 434、435、437 行
// orange、emerald、purple）；别的平台照品牌主色（lobe-icons 的 COLOR_PRIMARY，Kimi 取它字标里的蓝点）。
var (
	//go:embed icon_claude.svg
	iconClaude string
	//go:embed icon_openai.svg
	iconOpenAI string
	//go:embed icon_openai_dark.svg
	iconOpenAIDark string
	//go:embed icon_antigravity.svg
	iconAntigravity string
	//go:embed icon_deepseek.svg
	iconDeepSeek string
	//go:embed icon_kimi.svg
	iconKimi string
	//go:embed icon_kimi_dark.svg
	iconKimiDark string
	//go:embed icon_zhipu.svg
	iconZhipu string
	//go:embed icon_minimax.svg
	iconMiniMax string
	//go:embed icon_openrouter.svg
	iconOpenRouter string
)

// Catalog 是预置的平台，按网页上的先后。只读。
var Catalog = []reg.Platform{
	{Name: "anthropic", Title: "Anthropic", Icon: iconClaude, Color: "#f97316"},
	{Name: "openai", Title: "OpenAI", Icon: iconOpenAI, IconDark: iconOpenAIDark, Color: "#10b981"},
	{Name: "antigravity", Title: "Antigravity", Icon: iconAntigravity, Color: "#a855f7"},
	{Name: "deepseek", Title: "DeepSeek", Icon: iconDeepSeek, Color: "#4d6bfe"},
	{Name: "kimi", Title: "Kimi", Icon: iconKimi, IconDark: iconKimiDark, Color: "#1783ff"},
	{Name: "zhipu", Title: "智谱", Icon: iconZhipu, Color: "#3859ff"},
	{Name: "minimax", Title: "MiniMax", Icon: iconMiniMax, Color: "#f23f5d"},
	{Name: "openrouter", Title: "OpenRouter", Icon: iconOpenRouter, Color: "#6566f1"},
}
