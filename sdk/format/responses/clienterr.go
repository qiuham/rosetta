package responses

import (
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// 写给 OpenAI 入口客户端的错误。错误体照 OpenAI 的写法 {"error":{"message","type","param","code"}}
// （sub2api handler/openai_gateway_handler.go 第 3909 到 3923 行只写 type、message；我们补齐 param、code，
// 本包的 ParseError 也是先按 code 认种类）。流里的错误写成 response.failed 事件（entry.go ErrorEvent）。

// clientErr 是一种中间格式错误写给客户端的 type、code 和默认状态码。
type clientErr struct {
	typ, code string
	status    int
}

// clientErrs 按中间格式错误种类查。code 为空串时写 null。
var clientErrs = map[ir.ErrType]clientErr{
	ir.ErrInvalidRequest: {"invalid_request_error", "", 400},
	ir.ErrAuth:           {"authentication_error", "invalid_api_key", 401},
	ir.ErrPermission:     {"permission_error", "", 403},
	ir.ErrNotFound:       {"not_found_error", "", 404},
	ir.ErrTooLarge:       {"invalid_request_error", "request_too_large", 413},
	ir.ErrRateLimit:      {"rate_limit_error", "rate_limit_exceeded", 429},
	ir.ErrOverloaded:     {"server_error", "server_is_overloaded", 503},
	ir.ErrTimeout:        {"server_error", "timeout", 504},
	ir.ErrAPI:            {"server_error", "", 500},
}

func clientErrOf(e ir.ErrorInfo) clientErr {
	c, ok := clientErrs[e.Type]
	if !ok {
		c = clientErrs[ir.ErrAPI]
	}
	if e.Code != "" {
		c.code = e.Code
	}
	return c
}

// errorStatus 是错误该用的状态码：有就用，没有按种类取默认值。
func errorStatus(e ir.ErrorInfo) int {
	if e.Status > 0 {
		return e.Status
	}
	return clientErrOf(e).status
}

// ErrorBody 写 OpenAI 格式的错误体。例子：{"error":{"message":"key 不对","type":"authentication_error","param":null,"code":"invalid_api_key"}}。
func ErrorBody(e ir.ErrorInfo) []byte {
	c := clientErrOf(e)
	b := append(make([]byte, 0, 96+len(e.Message)), `{"error":{"message":`...)
	b = jsonw.AppendQuoted(b, e.Message)
	b = AppendStr(b, "type", c.typ)
	b = append(b, `,"param":null,"code":`...)
	b = appendNullable(b, c.code)
	return append(b, "}}"...)
}

// appendFailedError 写 response.failed 里的 error 对象 {"code","message"}。没有 code 时写 type（同 sub2api mapResponsesErrorCode）；
// 带具体 Code（如 context_length_exceeded）时也写 type，和 OpenAI 流式错误一致；其它错误形状不变。
func appendFailedError(b []byte, e ir.ErrorInfo) []byte {
	c := clientErrOf(e)
	code := c.code
	if code == "" {
		code = c.typ
	}
	b = append(b, `{"code":`...)
	b = jsonw.AppendQuoted(b, code)
	if e.Code != "" {
		b = AppendStr(b, "type", c.typ)
	}
	b = AppendStr(b, "message", e.Message)
	return append(b, '}')
}

// appendNullable 写字符串；空串写 null。
func appendNullable(b []byte, s string) []byte {
	if s == "" {
		return append(b, "null"...)
	}
	return jsonw.AppendQuoted(b, s)
}
