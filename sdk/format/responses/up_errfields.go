package responses

import (
	"math"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/llm/toolname"
)

// errField 是错误规则用到的字段。只认字符串：不是字符串的值当作没有（以前的规则这时比较不成立）。
type ErrorField struct {
	Type, Code, Message string
	Detail              string // detail.code：工作区停用等是 {"detail":{"code":"deactivated_workspace"}}（sub2api openai_team_linked_error.go 20-28）
	ResetsAt, ResetsIn  string // 数字或字符串的原文
	RawText             string // 合法 JSON 非对象（数组、字符串、数字）的原文：只用于旧的展示文字，不参与上下文超限判断
}

// ErrorFields 从错误体里提取错误字段。只读错误相关字段，不扫描合法 JSON 的任意键（防 echo 误报）；
// 非 JSON（以及非对象的纯文本 JSON）才把整个 body 当文字（截到 500 字节）。
// 支持的写法：error 对象/字符串、response.error、body.error、detail 字符串/对象（取 code）、顶层 code/type/message。
func ErrorFields(body []byte) ErrorField {
	var e ErrorField
	n, err := jsonv.Parse(body)
	if err != nil {
		e.Message = strings.TrimSpace(toolname.Truncate(string(body), 500))
		return e
	}
	if n.Kind() != jsonv.KindObject {
		if n.Kind() != jsonv.KindNull {
			e.RawText = strings.TrimSpace(toolname.Truncate(string(body), 500))
		}
		return e
	}
	if r := n.Get("response"); r != nil && r.Kind() == jsonv.KindObject {
		readErrorValue(r.Get("error"), &e)
	}
	readErrorValue(n.Get("error"), &e)
	if b := n.Get("body"); b != nil && b.Kind() == jsonv.KindObject {
		readErrorValue(b.Get("error"), &e)
	}
	if d := n.Get("detail"); d != nil {
		switch d.Kind() {
		case jsonv.KindObject:
			if e.Detail == "" {
				e.Detail = StrField(d, "code")
			}
			if e.Message == "" {
				e.Message = StrField(d, "message")
			}
		case jsonv.KindString:
			if e.Message == "" {
				e.Message = d.Str()
			}
		}
	}
	if e.Type == "" {
		if t := StrField(n, "type"); t != "error" && !strings.HasPrefix(t, "response.") {
			e.Type = t // 顶层 type 是事件名时不当错误类型
		}
	}
	if e.Code == "" {
		e.Code = StrField(n, "code")
	}
	if e.Message == "" {
		e.Message = StrField(n, "message")
	}
	if e.ResetsAt == "" {
		e.ResetsAt = scalar(n.Get("resets_at"))
	}
	if e.ResetsIn == "" {
		e.ResetsIn = scalar(n.Get("resets_in_seconds"))
	}
	return e
}

// readErrorValue 读错误对象或字符串；已经取到的字段不覆盖。
func readErrorValue(v *jsonv.Node, e *ErrorField) bool {
	if v == nil {
		return false
	}
	switch v.Kind() {
	case jsonv.KindObject:
		if e.Type == "" {
			e.Type = StrField(v, "type")
		}
		if e.Code == "" {
			e.Code = StrField(v, "code")
		}
		if e.Message == "" {
			e.Message = StrField(v, "message")
		}
		if e.ResetsAt == "" {
			e.ResetsAt = scalar(v.Get("resets_at"))
		}
		if e.ResetsIn == "" {
			e.ResetsIn = scalar(v.Get("resets_in_seconds"))
		}
		return true
	case jsonv.KindString:
		if e.Message == "" {
			e.Message = v.Str()
		}
		return true
	}
	return false
}

// scalar 是数字或字符串的文字；别的种类当作没有。
func scalar(n *jsonv.Node) string {
	switch {
	case n == nil:
		return ""
	case n.Kind() == jsonv.KindString:
		return n.Str()
	case n.Kind() == jsonv.KindNumber:
		return n.Num()
	}
	return ""
}

// parseInstant 读 Unix 秒（可带小数）或 RFC 3339 的时刻。
func ParseInstant(v string) (time.Time, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return time.Time{}, false
	}
	if sec, ok := ParseNumber(v); ok {
		if sec <= 0 || sec > float64(math.MaxInt32)*4 {
			return time.Time{}, false
		}
		whole, frac := math.Modf(sec)
		return time.Unix(int64(whole), int64(frac*1e9)), true
	}
	t, err := time.Parse(time.RFC3339, v)
	return t, err == nil
}

func ParseNumber(v string) (float64, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}
