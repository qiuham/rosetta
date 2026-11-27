// Package antigravity 是 Antigravity 上游转换器（实现名 antigravity）：Cloud Code 的 v1internal 请求和回复流。
// 外层是 Cloud Code 的包装，内层是 Gemini 的 generateContent。只当上游：rosetta 没有 Gemini 入口。
//
// 请求照官方 agy 组装（版本跟 official.yaml 的 client_version）（第 2 步；agy.go、request.go、parts.go、tools.go；值在 official.yaml，官方原文在资源文件）：
//
//	{"project":…,"requestId":"agent/…","request":{"contents":[…],"systemInstruction":{…},"tools":[…],"labels":{…},
//	 "generationConfig":{…},"sessionId":…},"model":…,"userAgent":"antigravity","requestType":"agent"}
//
// 起标题的请求是 requestType checkpoint。项目编号取 Attempt.NodeAttrs["project"]（业务包的凭据给）。
// 请求体直接拼字节（docs/host.md 17.5），写法（逗号后加不加空格）照选项 agy.json_style。工具 schema 按 Gemini 收的写法清洗（llm/schema）。
//
// 思考签名（thoughtSignature）装进 rs1：回复流里的签名放进 Delta.Ext[antigravity]{thoughtSignature, acct}，
// 入口转换器打包成 rs1.antigravity.…；下一轮带回时还原成 part 的 thoughtSignature（docs/plan-antigravity.md 3.2）。
//
// 回复流（stream.go）：每个 SSE 事件是 {"response":{candidates, usageMetadata, …}}，
// 读 response 下面的内容补出块的开始和结束。错误体是 Google 的 {"error":{code, message, status, details}}（errors.go）。
//
// 签名、工具 schema、错误的业务逻辑照 CPA、sub2api 的源码（逐项出处见 docs/plan-antigravity.md）；报文的样子照 agy 样本。
package antigravity

import (
	"errors"
	"strings"
)

// ErrWebSearch 表示请求带了网页搜索工具。还不转换，回客户端 400（docs/plan-antigravity.md 第九节）。
var ErrWebSearch = errors.New("rosetta 还不支持把网页搜索工具（web_search）发给 Antigravity")

// isClaudeModel 报告模型是不是经 Antigravity 的 Claude 模型：名字以 claude- 开头。其余算 Gemini 模型。
// 两类模型对签名、工具 schema 的要求不同（docs/plan-antigravity.md 3.2、3.4）。
func isClaudeModel(model string) bool { return strings.HasPrefix(model, "claude-") }
