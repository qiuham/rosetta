// Package llm 是大模型这一类应用共用的东西（设计稿 plan-core-sdk.md 4.1 的应用层）：格式名、中间格式（llm/ir）、
// 工具名缩短（llm/toolname）等。它只导入 core、sdk 和标准库，不导入转换器和业务包。
package llm

// Format 是格式名。同一个名字既可以当入口格式，也可以当上游格式。
// 例子：Claude Code 发 claude 格式；发给 Codex 的是 responses 格式。
type Format string

// OpCountTokens 是数 token 的操作名（core.Inspect.Op）：请求转给上游的 count_tokens（POST /v1/messages/count_tokens）。
const OpCountTokens = "count_tokens"

// AttrModels 是节点属性里这个号的模型清单（模型名用逗号分隔，Catalog 从上游拉到的）：转换器按它确认换出来的模型这个号接不接。
const AttrModels = "models"

// 格式名。
const (
	FormatClaude      Format = "claude"      // Anthropic Messages（POST /v1/messages）
	FormatResponses   Format = "responses"   // OpenAI Responses：Codex 后端、DeepSeek 的 /responses 吃的都是它
	FormatAntigravity Format = "antigravity" // Cloud Code v1internal：外层包装 + 内层 Gemini generateContent
	FormatChat        Format = "chat"        // OpenAI Chat Completions（POST /v1/chat/completions）：Kimi、DeepSeek 等都有
)
