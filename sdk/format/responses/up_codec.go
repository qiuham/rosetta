package responses

import "errors"

// MaxToolName 是 Responses 接口收的工具名最大长度（照 CPA codex_claude_request.go；call_id 也照这个缩短）。
const MaxToolName = 64

// ErrWebSearch 表示请求带了网页搜索工具。还不转换，回客户端 400（docs/host.md 9.2）。
var ErrWebSearch = errors.New("rosetta 还不支持网页搜索工具（web_search）")
