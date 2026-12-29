package responses

import (
	"bytes"
	"encoding/json"
	"strings"

	"rosetta/sdk/convert"
	"rosetta/sdk/format/openai"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
	"rosetta/sdk/llm/ir"
)

// fail 记下流里的失败（旧的错误对象入口；测试和内部包装用）。见 failEvent。
func (d *Decoder) fail(errObj json.RawMessage) {
	full := []byte(`{"error":`)
	t := bytes.TrimSpace(errObj)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		t = []byte("{}")
	}
	full = append(full, AppendCompact(nil, t)...)
	full = append(full, '}')
	d.failEvent(full, errObj)
}

// failEvent 用完整事件体判断上下文超限（保留 response.error、顶层 error/body.error 等全部字段），
// 命中时 Body 记提取后的标准错误字段（供上层分类/规范化，不带附带内容）；否则沿用旧的错误对象形状给客户端。
func (d *Decoder) failEvent(full []byte, legacyErr json.RawMessage) {
	if d.failure != nil {
		return
	}
	if _, ok := ContextLengthError(400, full); ok {
		e := ErrorFields(full)
		status := failureStatus(e)
		d.failure = &ir.Failure{Status: status, Body: errorBodyFromField(e)}
		return
	}
	t := bytes.TrimSpace(legacyErr)
	if len(t) == 0 || bytes.Equal(t, []byte("null")) {
		t = []byte("{}")
	}
	body := append([]byte(`{"error":`), AppendCompact(nil, t)...)
	body = append(body, '}')
	d.failure = &ir.Failure{Status: failureStatus(ErrorFields(body)), Body: body}
}

// errorEventBody 取 error 事件的错误对象。写法：{"type":"error","error":{…}}、字符串 error、
// {"type":"error","body":{"error":{…}}}，或错误字段直接在顶层 {"type":"error","code":…,"message":…}。
func errorEventBody(w *wireEvent) json.RawMessage {
	if v := w.data.Get("error"); v != nil && v.Kind() != jsonv.KindNull {
		return RawOf(v)
	}
	if b := ObjField(w.data, "body"); b != nil {
		if v := b.Get("error"); v != nil && v.Kind() != jsonv.KindNull {
			return RawOf(v)
		}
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
		first = false
	}
	if first {
		return nil
	}
	return append(b, '}')
}

// failureStatus 推断流里失败的状态码（docs/host.md 9.4）：
// server_is_overloaded、service_unavailable_error → 503；rate_limit_exceeded、usage_limit_reached → 429；其余 502。
func failureStatus(e ErrorField) int {
	for _, k := range []string{e.Code, e.Type} {
		switch strings.ToLower(strings.TrimSpace(k)) {
		case "server_is_overloaded", "service_unavailable_error":
			return 503
		case "rate_limit_exceeded", "usage_limit_reached":
			return 429
		}
	}
	return 502
}

// IsContextLengthField 报告提取出的错误字段是不是上下文窗口超限（包括 detail.code 的精确错误码）。
func IsContextLengthField(e ErrorField) bool {
	if openai.IsContextLengthError(e.Code, e.Type, e.Message) {
		return true
	}
	return e.Detail != "" && openai.IsContextLengthError(e.Detail, "", "")
}

// errorBodyFromField 把统一提取出的错误字段写成标准错误体，不带完整事件里的 instructions/output/usage。
func errorBodyFromField(e ErrorField) []byte {
	inner := []byte{'{'}
	first := true
	add := func(k, v string) {
		if v == "" {
			return
		}
		inner = jsonw.AppendQuoted(jsonw.AppendKey(inner, first, k), v)
		first = false
	}
	add("code", e.Code)
	add("type", e.Type)
	add("message", e.Message)
	inner = append(inner, '}')
	b := append([]byte(`{"error":`), inner...)
	if e.Detail != "" {
		b = append(b, `,"detail":{"code":`...)
		b = jsonw.AppendQuoted(b, e.Detail)
		b = append(b, '}')
	}
	return append(b, '}')
}

// ContextLengthError 识别上下文窗口超限，返回规范化的 400 错误（内部种类 invalid_request，
// wire code context_length_exceeded，保留原 message；空时用 context_length_exceeded）；不是返回 false。
func ContextLengthError(_ int, body []byte) (ir.ErrorInfo, bool) {
	e := ErrorFields(body)
	if !IsContextLengthField(e) {
		return ir.ErrorInfo{}, false
	}
	msg := e.Message
	if msg == "" {
		msg = "context_length_exceeded"
	}
	return ir.ErrorInfo{Status: 400, Type: ir.ErrInvalidRequest, Code: "context_length_exceeded", Message: msg}, true
}

// firstValidError 从候选错误值里取第一个有实际内容的（对象/字符串；空对象、空串、null 不算）。
func firstValidError(cands ...json.RawMessage) json.RawMessage {
	for _, raw := range cands {
		t := bytes.TrimSpace(raw)
		if len(t) == 0 || bytes.Equal(t, []byte("null")) {
			continue
		}
		if t[0] == '"' {
			var s string
			if json.Unmarshal(t, &s) == nil && s != "" {
				return raw
			}
			continue
		}
		body := append([]byte(`{"error":`), AppendCompact(nil, t)...)
		body = append(body, '}')
		e := ErrorFields(body)
		if e.Code != "" || e.Type != "" || e.Message != "" || e.Detail != "" {
			return raw
		}
	}
	return nil
}

// responseFailedError 按 response.error → 顶层 error → body.error → 顶层字段的顺序取 response.failed 的旧式错误体。
func responseFailedError(w *wireEvent) json.RawMessage {
	var cands []json.RawMessage
	if r := w.response(); r != nil {
		cands = append(cands, r.Error)
	}
	if e := w.data.Get("error"); e != nil {
		cands = append(cands, RawOf(e))
	}
	if b := ObjField(w.data, "body"); b != nil {
		if e := b.Get("error"); e != nil {
			cands = append(cands, RawOf(e))
		}
	}
	if raw := firstValidError(cands...); raw != nil {
		return raw
	}
	return errorEventBody(w)
}

// ParseError 见 conv.go。错误体的几种写法：
//
//	{"error":{"type":"usage_limit_reached","message":"…","resets_at":1763600000}}
//	{"error":{"code":"server_is_overloaded","message":"…"}}
//	{"error":"…"} 或 {"detail":"…"}，以及顶层 code/type/message、response.error、body.error
//
// 上下文超限统一成 400 + invalid_request + code context_length_exceeded；其它错误先按错误码（code，再 type）认，
// 认不出再按状态码。状态码小于 400 时（不该出现）按 502 报。
func ParseError(status int, body []byte) ir.ErrorInfo {
	if info, ok := ContextLengthError(status, body); ok {
		return info
	}
	return ParseErrorNoContext(status, body)
}

// ParseErrorNoContext 同 ParseError，但不把上下文超限改写成 400；用于 Codex 判成封号/停用等更高优先级时，
// 以及 Decoder 已提取出原始错误后的非上下文展示。
func ParseErrorNoContext(status int, body []byte) ir.ErrorInfo {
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
		msg = "上游回 " + itoa(status) + " " + convert.StatusText(status)
	}
	return ir.ErrorInfo{Status: status, Type: typ, Message: msg}
}

// errorFields 取错误对象和给人看的文字。
func errorFields(body []byte) (wireError, string) {
	e := ErrorFields(body)
	we := wireError{Type: e.Type, Code: e.Code, Message: e.Message}
	msg := e.Message
	if msg == "" {
		msg = firstNonEmpty(e.Code, e.Type, e.RawText)
	}
	return we, msg
}

// wireError 是错误对象里用到的字段。
type wireError struct {
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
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
	case "context_length_exceeded", "context_too_large", "context_window_exceeded", "invalid_request_error", "invalid_prompt", "invalid_encrypted_content":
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
