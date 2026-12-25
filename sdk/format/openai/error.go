package openai

import (
	"strings"

	"rosetta/sdk/llm/ir"
)

// ErrorPrefix 是 OpenAI 的 Chat、Responses 格式没有 is_error 字段时，加在工具结果文字前的前缀。
const ErrorPrefix = "Error: "

// MarkError 找第一段非空文字，返回它的下标（写的时候在前面加 ErrorPrefix）。
// 没有非空文字时在最前面补一段 "Error:"，返回补过的副本和 -1。
func MarkError(content []ir.Block) ([]ir.Block, int) {
	for i := range content {
		if content[i].Kind == ir.KindText && !content[i].Text.IsEmpty() {
			return content, i
		}
	}
	out := make([]ir.Block, 0, len(content)+1)
	out = append(out, ir.Block{Kind: ir.KindText, Text: ir.S(strings.TrimSpace(ErrorPrefix))})
	return append(out, content...), -1
}

// ToolCallProblemText 返回工具调用被丢弃时的 what 和 reason（Chat、Responses 共用；连续性等格式要求由调用方补）。
func ToolCallProblemText(p ir.ToolCallProblem) (what, reason string) {
	switch p {
	case ir.ToolCallMissingContent:
		return "tool_use", "tool_use 块缺内容"
	case ir.ToolCallMissingID:
		return "tool_use", "工具调用缺少编号"
	case ir.ToolCallDuplicateID:
		return "tool_use", "同一条消息里工具调用编号重复"
	default:
		return "tool_use", "工具调用没有对应的结果"
	}
}

// ToolResultProblemText 返回工具结果被丢弃时的 what 和 reason。
func ToolResultProblemText(p ir.ToolResultProblem) (what, reason string) {
	switch p {
	case ir.ToolResultMissingContent:
		return "tool_result", "tool_result 块缺内容"
	case ir.ToolResultMissingID:
		return "tool_result", "工具结果缺少编号"
	default:
		return "tool_result", "工具结果没有对应的工具调用"
	}
}

// IsContextLengthError 报告错误是不是模型上下文窗口超限（确定性客户端错误，不该重试/换号）。
// 精确上下文错误码优先；明确的鉴权、停用、账单、额度错误不因描述性文字覆盖；message 只匹配上下文超限的明确写法。
func IsContextLengthError(code, errType, message string) bool {
	c, t := strings.ToLower(strings.TrimSpace(code)), strings.ToLower(strings.TrimSpace(errType))
	for _, s := range []string{c, t} {
		switch s {
		case "context_length_exceeded", "context_too_large", "context_window_exceeded":
			return true
		}
	}
	if nonContextCode(c) || nonContextCode(t) {
		return false
	}
	m := strings.ToLower(strings.TrimSpace(message))
	if m == "" {
		return false
	}
	for _, p := range []string{
		"context_length_exceeded", "context_too_large", "context_window_exceeded", "prompt is too long",
	} {
		if strings.Contains(m, p) {
			return true
		}
	}
	exceeded := strings.Contains(m, "exceed") || strings.Contains(m, "too long") ||
		strings.Contains(m, "too large") || strings.Contains(m, "too many tokens") || strings.Contains(m, "too big")
	if !exceeded {
		return false
	}
	if strings.Contains(m, "context window") || strings.Contains(m, "context length") || strings.Contains(m, "context limit") ||
		strings.Contains(m, "maximum context") || strings.Contains(m, "max context") {
		return true
	}
	if strings.Contains(m, "token limit") && strings.Contains(m, "context") {
		return true
	}
	if strings.Contains(m, "input_too_large") &&
		(strings.Contains(m, "prompt") || strings.Contains(m, "context") || strings.Contains(m, "token")) {
		return true
	}
	return false
}

// nonContextCode 是明确的非上下文业务错误码：即使 message 提到 context，也不归成上下文超限。
func nonContextCode(c string) bool {
	switch c {
	case "invalid_api_key", "authentication_error", "token_expired", "refresh_token_reused",
		"account_deactivated", "deactivated_workspace", "billing_config_error", "billing_hard_limit_reached",
		"payment_required", "insufficient_quota", "usage_limit_reached", "exceeded_current_quota_error":
		return true
	}
	return false
}
