package responses

import (
	"bytes"
	"encoding/json"
	"strconv"

	"rosetta/sdk/jsonv"
	"rosetta/sdk/jsonw"
)

// 下面是直接拼 JSON 字节用的小函数（docs/host.md 17.5）。不用 reflect 编码。

// jsonString 把字符串写成 JSON 值。
func jsonString(s string) json.RawMessage { return jsonw.AppendQuoted(nil, s) }

// appendKey 写 `,"k":`；first 为真时不写逗号。k 是本包写死的键名，不用转义。
func AppendKey(dst []byte, first bool, k string) []byte {
	if !first {
		dst = append(dst, ',')
	}
	dst = append(dst, '"')
	dst = append(dst, k...)
	return append(dst, '"', ':')
}

// appendStr 写 `,"k":"v"`。
func AppendStr(dst []byte, k, v string) []byte {
	return jsonw.AppendQuoted(AppendKey(dst, false, k), v)
}

func AppendBool(dst []byte, v bool) []byte { return strconv.AppendBool(dst, v) }

// appendCompact 追加一个 JSON 值，去掉字符串外的空白（和 encoding/json 写 RawMessage 一样）。
// 空的写 null。只用在小值上（附加信息、结构化输出的 schema）；工具 schema 原样搬。
func AppendCompact(dst, raw []byte) []byte {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return append(dst, "null"...)
	}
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

// strField 读对象 n 的字符串字段；没有或不是字符串返回 ""。
func StrField(n *jsonv.Node, k string) string {
	if c := n.Get(k); c != nil && c.Kind() == jsonv.KindString {
		return c.Str()
	}
	return ""
}

// intField 读对象 n 的整数字段；没有或不是整数返回 0, false。
func intField(n *jsonv.Node, k string) (int, bool) {
	c := n.Get(k)
	if c == nil || c.Kind() != jsonv.KindNumber {
		return 0, false
	}
	v, err := strconv.Atoi(c.Num())
	return v, err == nil
}

// objField 读对象 n 的对象字段；没有或不是对象返回 nil。
func ObjField(n *jsonv.Node, k string) *jsonv.Node {
	if c := n.Get(k); c != nil && c.Kind() == jsonv.KindObject {
		return c
	}
	return nil
}

// rawOf 返回节点的 JSON 字节：没改过的是原文，改过的（response_raw 规则）重新写。
func RawOf(n *jsonv.Node) json.RawMessage {
	if n == nil {
		return nil
	}
	if r := n.Raw(); r != nil {
		return r
	}
	return n.Encode(nil)
}

// appendKeyQuoted 写 `,"k":`，k 要转义（来自客户端的键名）。
func appendKeyQuoted(dst []byte, first bool, k string) []byte {
	if !first {
		dst = append(dst, ',')
	}
	return append(jsonw.AppendQuoted(dst, k), ':')
}
