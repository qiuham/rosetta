package antigravity

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"rosetta/sdk/convert"

	"rosetta/sdk/llm/ir"
	"rosetta/sdk/llm/toolname"
)

// parseError 把上游的错误体读成给客户端的错误。错误体是 Google 的写法：
//
//	{"error":{"code":429,"message":"Resource has been exhausted (e.g. check quota).","status":"RESOURCE_EXHAUSTED","details":[…]}}
//
// 也认外面套一层数组的写法 [{"error":{…}}]（Google 流式接口不带 alt=sse 时这样回，推断带了不会出现）。
// 种类先按 error.status 认，认不出按 HTTP 状态码。文字取 error.message。状态码小于 400 时（不该出现）按 502 报。
func parseError(status int, body []byte) ir.ErrorInfo {
	if status < 400 {
		status = 502
	}
	e := parseGoogleError(body)
	typ, ok := statusKind(e.Status)
	if !ok {
		typ = httpKind(status)
	}
	msg := e.Message
	switch {
	case msg == "" && e.Status != "":
		msg = e.Status
	case msg == "" && e.Status == "":
		msg = strings.TrimSpace(toolname.Truncate(string(body), 500))
	}
	if msg == "" {
		msg = "上游回 " + strconv.Itoa(status) + " " + convert.StatusText(status)
	}
	return ir.ErrorInfo{Status: status, Type: typ, Message: msg}
}

// googleError 是 Google 错误对象里用到的字段。
type googleError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

func parseGoogleError(body []byte) googleError {
	var v struct {
		Error googleError `json:"error"`
	}
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '[' {
		var arr []json.RawMessage
		if json.Unmarshal(body, &arr) != nil || len(arr) == 0 {
			return googleError{}
		}
		body = arr[0]
	}
	_ = json.Unmarshal(body, &v)
	return v.Error
}

// statusKind 按 Google 的错误状态认种类。
func statusKind(s string) (ir.ErrType, bool) {
	switch s {
	case "INVALID_ARGUMENT", "FAILED_PRECONDITION", "OUT_OF_RANGE":
		return ir.ErrInvalidRequest, true
	case "UNAUTHENTICATED":
		return ir.ErrAuth, true
	case "PERMISSION_DENIED":
		return ir.ErrPermission, true
	case "NOT_FOUND":
		return ir.ErrNotFound, true
	case "RESOURCE_EXHAUSTED":
		return ir.ErrRateLimit, true
	case "UNAVAILABLE":
		return ir.ErrOverloaded, true
	case "DEADLINE_EXCEEDED":
		return ir.ErrTimeout, true
	}
	return "", false
}

// httpKind 按 HTTP 状态码认种类。
func httpKind(status int) ir.ErrType {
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
