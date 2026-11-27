package responses

import (
	"bytes"
	"encoding/json"
	"strings"

	"rosetta/sdk/plugin"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
)

// fail 记下流里的失败。errObj 是错误对象 {type, code, message, …}；Body 统一包成 {"error":errObj}。
// 只记第一次。
func (d *Decoder) fail(errObj json.RawMessage) {
	if d.failure != nil {
		return
	}
	if len(bytes.TrimSpace(errObj)) == 0 || string(bytes.TrimSpace(errObj)) == "null" {
		errObj = json.RawMessage(`{}`)
	}
	body := append([]byte(`{"error":`), AppendCompact(nil, errObj)...)
	body = append(body, '}')
	d.failure = &ir.Failure{Status: failureStatus(parseErr(errObj)), Body: body}
}

// errorEventBody 取 error 事件的错误对象。两种写法：{"type":"error","error":{…}}，
// 或错误字段直接在顶层 {"type":"error","code":…,"message":…}。
// 后一种按键名排序写 code、message、param（有的才写）。
func errorEventBody(w *wireEvent) json.RawMessage {
	if e := ObjField(w.data, "error"); e != nil {
		return RawOf(e)
	}
	b := []byte{'{'}
	first := true
	for _, k := range []string{"code", "message"} {
		if v := StrField(w.data, k); v != "" {
			b = jsonw.AppendQuoted(AppendKey(b, first, k), v)
			first = false
		}
	}
	if p := w.data.Get("param"); p != nil && p.Kind() != jsonv.KindNull {
		b = AppendCompact(AppendKey(b, first, "param"), RawOf(p))
	}
	return append(b, '}')
}

// failureStatus 推断流里失败的状态码（docs/host.md 9.4）：
// server_is_overloaded、service_unavailable_error → 503；rate_limit_exceeded、usage_limit_reached → 429；其余 502。
func failureStatus(e wireError) int {
	for _, k := range []string{e.Code, e.Type} {
		switch k {
		case "server_is_overloaded", "service_unavailable_error":
			return 503
		case "rate_limit_exceeded", "usage_limit_reached":
			return 429
		}
	}
	return 502
}

// wireError 是错误对象里用到的字段。
type wireError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func parseErr(raw json.RawMessage) wireError {
	var e wireError
	_ = json.Unmarshal(raw, &e)
	return e
}

// ParseError 见 conv.go。错误体的几种写法：
//
//	{"error":{"type":"usage_limit_reached","message":"…","resets_at":1763600000}}
//	{"error":{"code":"server_is_overloaded","message":"…"}}
//	{"error":"…"} 或 {"detail":"…"}
//
// 种类先按错误码（code，再 type）认，认不出再按状态码。状态码小于 400 时（不该出现）按 502 报。
func ParseError(status int, body []byte) ir.ErrorInfo {
	if status < 400 {
		status = 502
	}
	e, msg := errorFields(body)
	typ, ok := codeType(e.Code)
	if !ok {
		typ, ok = codeType(e.Type)
	}
	if !ok {
		typ = statusType(status)
	}
	if msg == "" {
		msg = "上游回 " + itoa(status) + " " + plugin.StatusText(status)
	}
	return ir.ErrorInfo{Status: status, Type: typ, Message: msg}
}

// errorFields 取错误对象和给人看的文字。
func errorFields(body []byte) (wireError, string) {
	var v struct {
		Error  json.RawMessage `json:"error"`
		Detail json.RawMessage `json:"detail"`
	}
	var e wireError
	if json.Unmarshal(body, &v) != nil {
		return e, strings.TrimSpace(toolname.Truncate(string(body), 500))
	}
	var s string
	switch {
	case json.Unmarshal(v.Error, &e) == nil && (e.Message != "" || e.Code != "" || e.Type != ""):
		msg := e.Message
		if msg == "" {
			msg = firstNonEmpty(e.Code, e.Type)
		}
		return e, msg
	case json.Unmarshal(v.Error, &s) == nil && s != "":
		return e, s
	case json.Unmarshal(v.Detail, &s) == nil && s != "":
		return e, s
	}
	return e, ""
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// codeType 按错误码认种类。
func codeType(code string) (ir.ErrType, bool) {
	switch code {
	case "usage_limit_reached", "rate_limit_exceeded", "rate_limit_error":
		return ir.ErrRateLimit, true
	case "server_is_overloaded", "service_unavailable_error", "slow_down":
		return ir.ErrOverloaded, true
	case "context_length_exceeded", "invalid_request_error", "invalid_prompt", "invalid_encrypted_content":
		return ir.ErrInvalidRequest, true
	case "invalid_api_key", "token_expired", "authentication_error":
		return ir.ErrAuth, true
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
	case 403:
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
