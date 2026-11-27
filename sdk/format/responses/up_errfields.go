package responses

import (
	"math"
	"strconv"
	"strings"
	"time"

	"rosetta/sdk/jsonv"
)

// errField 是错误规则用到的字段。只认字符串：不是字符串的值当作没有（以前的规则这时比较不成立）。
type ErrorField struct {
	Type, Code, Message string
	Detail              string // detail.code：工作区停用等是 {"detail":{"code":"deactivated_workspace"}}（sub2api openai_team_linked_error.go 20-28）
	ResetsAt, ResetsIn  string // 数字或字符串的原文
}

func ErrorFields(body []byte) ErrorField {
	var e ErrorField
	n, err := jsonv.Parse(body)
	if err != nil || n.Kind() != jsonv.KindObject {
		return e
	}
	if d := n.Get("detail"); d != nil && d.Kind() == jsonv.KindObject {
		e.Detail = StrField(d, "code")
	}
	o := n.Get("error")
	if o == nil || o.Kind() != jsonv.KindObject {
		return e
	}
	e.Type, e.Code, e.Message = StrField(o, "type"), StrField(o, "code"), StrField(o, "message")
	e.ResetsAt, e.ResetsIn = scalar(o.Get("resets_at")), scalar(o.Get("resets_in_seconds"))
	return e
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
