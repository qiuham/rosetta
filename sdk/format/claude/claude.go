// Package claude 是 Claude 入口转换器（Anthropic Messages，POST /v1/messages；设计稿 plan-core-sdk.md 第十一节 1A）：
// Claude Messages 请求 → 中间格式；中间格式事件 → Claude SSE 或 JSON；错误写成 Claude 错误体。
// 代码从 codec/claude 的入口一半搬来，写出的字节和以前相同；接口见 entry.go。当上游的一半在 1B 搬。
//
// 签名（docs/host.md 第八节）：
//   - 写给客户端：thinking 块的 Ext 来自别家（例如 Ext[responses]）时，signature 写成 ir.PackSig 打的包。
//     别家的签名挂在文字、工具调用块上时，在那个块后面补一个“只有签名的思考块”（dir=prev）。
//   - 读请求：signature 以 rs1. 开头就拆包，放回 Ext[包里的格式]；
//     不是 rs1. 开头的（真 Claude 签名）留在 Ext[claude].Known["signature"]，上游编码时丢弃并记进 Dropped。
package claude

import (
	"errors"

	"rosetta/sdk/convert"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// Codec 是 claude 格式包。零值可用。
type Codec struct{}

// SessionOrder 是会话标识候选名的顺序，取第一个有值的。
func (Codec) SessionOrder() []string {
	return []string{"metadata.user_id.session_id", "header.x-claude-code-session-id", "header.x-session-affinity"}
}

// errTypes 是中间格式错误种类到 claude 错误类型的对照（docs/host.md 10.3）。
var errTypes = map[ir.ErrType]string{
	ir.ErrInvalidRequest: "invalid_request_error",
	ir.ErrAuth:           "authentication_error",
	ir.ErrPermission:     "permission_error",
	ir.ErrNotFound:       "not_found_error",
	ir.ErrTooLarge:       "request_too_large",
	ir.ErrRateLimit:      "rate_limit_error",
	ir.ErrOverloaded:     "overloaded_error",
	ir.ErrTimeout:        "api_error",
	ir.ErrAPI:            "api_error",
}

// 错误种类没写状态码时用的默认值。
var errStatus = map[ir.ErrType]int{
	ir.ErrInvalidRequest: 400,
	ir.ErrAuth:           401,
	ir.ErrPermission:     403,
	ir.ErrNotFound:       404,
	ir.ErrTooLarge:       413,
	ir.ErrRateLimit:      429,
	ir.ErrOverloaded:     529,
	ir.ErrTimeout:        504,
	ir.ErrAPI:            500,
}

// appendErrorObj 写 Claude 错误里的 error 对象：{"type":"rate_limit_error","message":"…"}。
func appendErrorObj(b []byte, e ir.ErrorInfo) []byte {
	t, ok := errTypes[e.Type]
	if !ok {
		t = "api_error"
	}
	b = append(b, `{"type":`...)
	b = jsonw.AppendQuoted(b, t)
	b = append(b, `,"message":`...)
	b = jsonw.AppendQuoted(b, e.Message)
	return append(b, '}')
}

// ErrorBody 按 Claude 错误格式写错误体：{"type":"error","error":{"type":"rate_limit_error","message":"…"}}。
// 认证失败、请求太大这类还没解析请求的错误，server 也用它。
func ErrorBody(e ir.ErrorInfo) []byte {
	b := append(make([]byte, 0, 64+len(e.Message)), `{"type":"error","error":`...)
	return append(appendErrorObj(b, e), '}')
}

// errorStatus 返回错误该用的状态码：有就用，没有按种类取默认值。
func errorStatus(e ir.ErrorInfo) int {
	if e.Status > 0 {
		return e.Status
	}
	if s, ok := errStatus[e.Type]; ok {
		return s
	}
	return 500
}

// requestInfo 是 Peek 读出的东西。例子：{claude-sonnet-4-5, true, {header.x-claude-code-session-id: 1f2e…}}。
type requestInfo struct {
	Model        string
	Stream       bool
	Effort       string // output_config.effort
	SessionCands map[string]string
}

// peek 只读模型名、要不要流式、会话标识候选，不建中间格式。返回 error 表示客户端的错（回 400）。
func (Codec) peek(body jsonv.Body, h convert.Header) (requestInfo, error) {
	if body.JSON == nil {
		return requestInfo{}, notJSON(body.Raw)
	}
	f, err := asObj(body.JSON, atBody)
	if err != nil {
		return requestInfo{}, err
	}
	model, ok, err := f.str("model", atReq)
	if err != nil {
		return requestInfo{}, err
	}
	if !ok || model == "" {
		return requestInfo{}, errors.New("请求缺少 model")
	}
	stream, _, err := f.boolField("stream", atReq)
	if err != nil {
		return requestInfo{}, err
	}
	return requestInfo{Model: model, Stream: stream, Effort: text(body.JSON.Get("output_config").Get("effort")), SessionCands: sessionCands(f.get("metadata"), h)}, nil
}
