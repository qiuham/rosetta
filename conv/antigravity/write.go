package antigravity

import (
	"bytes"
	"encoding/json"
	"unicode/utf8"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
)

// 直接拼 JSON 字节用的小函数（docs/host.md 17.5）。

// appendKey 写 `,"k":`；first 为真时不写逗号。k 是本包写死的键名，不用转义。
func appendKey(dst []byte, first bool, k string) []byte {
	if !first {
		dst = append(dst, ',')
	}
	dst = append(dst, '"')
	dst = append(dst, k...)
	return append(dst, '"', ':')
}

// appendStr 写 `,"k":"v"`。
func appendStr(dst []byte, k, v string) []byte {
	return jsonw.AppendQuoted(appendKey(dst, false, k), v)
}

// appendObject 追加一个 JSON 对象（工具参数），写成紧凑、干净的写法：
// 原文是合法 UTF-8、没有 \u 转义时只去掉字符串外的空白；否则解析后用 doc 的规范写法（坏的 UTF-8 换成 U+FFFD）。
// 空的、null、不是对象的写 {}，返回 false。
func appendObject(dst []byte, raw []byte) ([]byte, bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return append(dst, '{', '}'), len(raw) == 0 || string(raw) == "null"
	}
	if utf8.Valid(raw) && !bytes.Contains(raw, []byte(`\u`)) {
		return appendCompact(dst, raw), true
	}
	n, err := jsonv.Parse(raw)
	if err != nil || n.Kind() != jsonv.KindObject {
		return append(dst, '{', '}'), false
	}
	return n.AppendCompact(dst), true
}

// appendCompact 追加一个 JSON 值，去掉字符串外的空白。
func appendCompact(dst, raw []byte) []byte {
	if !hasSpace(raw) {
		return append(dst, raw...)
	}
	in := false
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case in && c == '\\' && i+1 < len(raw):
			dst = append(dst, c, raw[i+1])
			i++
			continue
		case c == '"':
			in = !in
		case !in && (c == ' ' || c == '\t' || c == '\n' || c == '\r'):
			continue
		}
		dst = append(dst, c)
	}
	return dst
}

func hasSpace(b []byte) bool {
	for _, c := range b {
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			return true
		}
	}
	return false
}

// rawString 读一个 JSON 字符串值的文字。不是字符串返回 ""。没有转义时不解码。
func rawString(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return ""
	}
	if bytes.IndexByte(raw[1:len(raw)-1], '\\') < 0 {
		return string(raw[1 : len(raw)-1])
	}
	var v string
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	return v
}

// jsonString 把字符串写成 JSON 值。
func jsonString(s string) json.RawMessage { return jsonw.AppendQuoted(nil, s) }

// strField 读对象 n 的字符串字段；没有或不是字符串返回 ""。
func strField(n *jsonv.Node, k string) string {
	if c := n.Get(k); c != nil && c.Kind() == jsonv.KindString {
		return c.Str()
	}
	return ""
}
