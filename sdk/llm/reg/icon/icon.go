// Package icon 是平台和客户端登记（rosetta/sdk/llm/reg）用的图标，SVG 原文。同一家的平台和客户端共用一份
// （例：平台 anthropic 和客户端 claude_code）。出处和许可见 license.txt。
package icon

import _ "embed"

// 图标。Dark 结尾的是深色主题用的。
var (
	//go:embed claude.svg
	Claude string
	//go:embed openai.svg
	OpenAI string
	//go:embed openai_dark.svg
	OpenAIDark string
	//go:embed antigravity.svg
	Antigravity string
	//go:embed deepseek.svg
	DeepSeek string
	//go:embed minimax.svg
	MiniMax string
	//go:embed zai.svg
	Zai string
	//go:embed zai_dark.svg
	ZaiDark string
	//go:embed moonshot.svg
	Moonshot string
	//go:embed moonshot_dark.svg
	MoonshotDark string
	//go:embed alibabacloud.svg
	AlibabaCloud string
)
