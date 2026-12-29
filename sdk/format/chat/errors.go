package chat

import (
	"strconv"
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
	"rosetta/sdk/sse"
)

// 错误体照 OpenAI 的写法 {"error":{"message","type","param","code"}}，两头共用这一张表：
// 入口写给客户端时按中间格式的错误种类查 type、code；上游回的错误按 code、type 认回种类（parseError）。
// 表和 responses 入口（sdk/format/responses/clienterr.go）的相同：两个都是 OpenAI 的错误体，转换器包之间不互相导入。

// openaiErr 是一种中间格式错误的 type、code 和默认状态码。
type openaiErr struct {
	typ, code string
	status    int
}

// openaiErrs 按中间格式错误种类查。code 为空串时写 null。
var openaiErrs = map[ir.ErrType]openaiErr{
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

func openaiErrOf(e ir.ErrorInfo) openaiErr {
	c, ok := openaiErrs[e.Type]
	if !ok {
		c = openaiErrs[ir.ErrAPI]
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
	return openaiErrOf(e).status
}

// ErrorBody 写 OpenAI 格式的错误体。例子：{"error":{"message":"key 不对","type":"authentication_error","param":null,"code":"invalid_api_key"}}。
func ErrorBody(e ir.ErrorInfo) []byte {
	c := openaiErrOf(e)
	b := append(make([]byte, 0, 96+len(e.Message)), `{"error":{"message":`...)
	b = jsonw.AppendQuoted(b, e.Message)
	b = append(b, `,"type":`...)
	b = jsonw.AppendQuoted(b, c.typ)
	b = append(b, `,"param":null,"code":`...)
	if c.code == "" {
		b = append(b, "null"...)
	} else {
		b = jsonw.AppendQuoted(b, c.code)
	}
	return append(b, "}}"...)
}

// errorEvent 是写过内容以后流里的错误：一块 data: {"error":{…}}（chat 流没有专门的错误事件；OpenAI 和 CPA 都这样写），
// 之后不写 [DONE]，客户端看到流没正常结束。
func errorEvent(e ir.ErrorInfo) *sse.Event {
	return &sse.Event{Data: jsonv.ParseBodyTrusted(ErrorBody(e))}
}

// wireError 是上游错误对象里用到的字段。code 可能是字符串或数字（OpenRouter 写数字状态码）。
type wireError struct {
	typ, code, message string
}

// errorFields 读错误体：{"error":{"type","code","message"}}、{"error":"…"}、{"detail":"…"}，别的当文字（截到 500 字节）。
func errorFields(body []byte) (wireError, string) {
	var e wireError
	n, err := jsonv.Parse(body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return e, strings.TrimSpace(toolname.Truncate(string(body), 500))
	}
	switch o := n.Get("error"); {
	case o != nil && o.Kind() == jsonv.KindObject:
		e = errObject(o)
		return e, firstNonEmpty(e.message, e.code, e.typ)
	case o != nil && o.Kind() == jsonv.KindString:
		return e, o.Str()
	}
	return e, jsonv.StrField(n, "detail")
}

// errObject 读错误对象的 type、code、message。
func errObject(o *jsonv.Node) wireError {
	e := wireError{typ: jsonv.StrField(o, "type"), message: jsonv.StrField(o, "message")}
	if c := o.Get("code"); c != nil {
		switch c.Kind() {
		case jsonv.KindString:
			e.code = c.Str()
		case jsonv.KindNumber:
			e.code = c.Num()
		}
	}
	return e
}

// parseError 把上游的错误回复认成中间格式的错误：种类先按 code、再按 type 认，认不出按状态码。
// 状态码小于 400 时（流里的错误）：code 是 400 到 599 的数字就用它，否则按种类的默认值，再不行 502。
func parseError(status int, body []byte) ir.ErrorInfo {
	e, msg := errorFields(body)
	typ, ok := codeType(e.code)
	if !ok {
		typ, ok = codeType(e.typ)
	}
	if status < 400 {
		if n, err := strconv.Atoi(e.code); err == nil && n >= 400 && n < 600 {
			status = n
		} else if ok {
			status = openaiErrs[typ].status
		} else {
			status = 502
		}
	}
	if !ok {
		typ = statusType(status)
	}
	if msg == "" {
		msg = "上游回 " + strconv.Itoa(status) + " " + convert.StatusText(status)
	}
	return ir.ErrorInfo{Status: status, Type: typ, Message: msg}
}

// codeType 按错误码认种类（OpenAI、DeepSeek、Kimi 文档里的写法；Kimi 的 exceeded_current_quota_error、engine_overloaded_error 推断，没核实）。
func codeType(code string) (ir.ErrType, bool) {
	switch code {
	case "rate_limit_exceeded", "rate_limit_error", "insufficient_quota", "exceeded_current_quota_error":
		return ir.ErrRateLimit, true
	case "server_is_overloaded", "engine_overloaded_error", "service_unavailable_error":
		return ir.ErrOverloaded, true
	case "context_length_exceeded", "invalid_request_error", "invalid_prompt":
		return ir.ErrInvalidRequest, true
	case "invalid_api_key", "authentication_error", "invalid_authentication_error":
		return ir.ErrAuth, true
	case "permission_error", "permission_denied_error":
		return ir.ErrPermission, true
	case "not_found_error", "model_not_found", "resource_not_found_error":
		return ir.ErrNotFound, true
	}
	return "", false
}

// statusType 按状态码认种类。
func statusType(status int) ir.ErrType {
	switch status {
	case 400, 422:
		return ir.ErrInvalidRequest
	case 401:
		return ir.ErrAuth
	case 402, 403:
		return ir.ErrPermission
	case 404:
		return ir.ErrNotFound
	case 413:
		return ir.ErrTooLarge
	case 429:
		return ir.ErrRateLimit
	case 408, 504:
		return ir.ErrTimeout
	case 503, 529:
		return ir.ErrOverloaded
	}
	return ir.ErrAPI
}
