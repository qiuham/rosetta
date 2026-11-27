package llm

import "strings"

// 请求类别（11-24 用户定：分类是大模型应用层的事，不归转换器）。应用层看请求认出类别（Classify），放进 core.Inspect.Class，
// 核心原样交给上游转换器（core.Attempt.Class）；上游转换器只管按类别照官方组装（请求类别头、beta、换模型等）。应用层自己造的
// 请求（例：会话开始时的额度探测）直接带上类别。核心只转交字符串，不认这些名字。名字暂定。
const (
	ClassMain       = "main"        // 对话的主请求（空串也算）
	ClassSubagent   = "subagent"    // 子代理的请求
	ClassTitle      = "title"       // 起标题
	ClassQuotaProbe = "quota_probe" // 额度探测：max_tokens 1，问一个字，只为拿回复头里的用量
	ClassFollowup   = "followup"    // 下一句建议
	ClassSummary    = "summary"     // 别的辅助请求（没有思考参数的：摘要、压缩等）
)

// View 是分类要看的几样，入口转换器从请求里只读出来（不建中间值）。
type View struct {
	HasSystem    bool
	MaxTokens    int    // 没写时 0
	Messages     int    // 消息条数
	OnlyText     string // 只有一条用户消息、内容是字符串时的内容
	HasThinking  bool   // 带思考参数
	TitleSchema  bool   // 输出格式是 json_schema，属性只有 title 一个
	LastUserText string // 最后一条用户消息的第一段文字
	HasFallbacks bool   // 带 fallbacks（备用模型）
	Subagent     bool   // 客户端自己标了是子代理（例：Claude Code 的 billing 块 cc_is_subagent=true）
}

// followupPrefix 是下一句建议请求最后一条用户消息的开头（Claude Code 2.1.331 样本 tui-unset/tool/025）。
const followupPrefix = "[SUGGESTION MODE:"

// Classify 认请求的类别。规则照 Claude Code 2.1.331 直连官方的样本（tui-unset）推的：
//   - 额度探测：没有系统提示、max_tokens 1、只有一条用户消息、内容是 "quota"（two-turn/009）；
//   - 起标题：没有思考参数、输出格式是只有 title 的 json_schema（two-turn/022）；
//   - 别的没有思考参数的：辅助请求（摘要等）；
//   - 下一句建议：带 fallbacks，或最后一条用户消息以 "[SUGGESTION MODE:" 开头（tool/025）；
//   - 客户端标了子代理的：子代理；
//   - 其余：主请求。
func Classify(v View) string {
	switch {
	case !v.HasSystem && v.MaxTokens == 1 && v.Messages == 1 && v.OnlyText == "quota":
		return ClassQuotaProbe
	case !v.HasThinking && v.TitleSchema:
		return ClassTitle
	case !v.HasThinking:
		return ClassSummary
	case v.HasFallbacks || strings.HasPrefix(v.LastUserText, followupPrefix):
		return ClassFollowup
	case v.Subagent:
		return ClassSubagent
	}
	return ClassMain
}
