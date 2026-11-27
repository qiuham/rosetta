package jsonv

import (
	"bytes"
	"unsafe"
)

// Body 是报文体。能解析成 JSON 时 JSON 非 nil；否则按原始字节存在 Raw。
// 两者都为空表示没有报文体。
//
// Raw 和 JSON 树一样当不可变用：要改就换一个新切片，不要原地写。
type Body struct {
	JSON *Node
	Raw  []byte
}

// ParseBody 把字节解析成 Body。不是合法 JSON 就当原始字节，不报错。
func ParseBody(b []byte) Body {
	if len(b) == 0 {
		return Body{}
	}
	n, err := Parse(b)
	if err != nil {
		return Body{Raw: b}
	}
	return Body{JSON: n}
}

// ParseBodyTrusted 同 ParseBody，但用 ParseTrusted：只给调用方自己写出的字节用。
func ParseBodyTrusted(b []byte) Body {
	if len(b) == 0 {
		return Body{}
	}
	n, err := ParseTrusted(b)
	if err != nil {
		return Body{Raw: b}
	}
	return Body{JSON: n}
}

// Bytes 序列化报文体。没改过的 JSON 树原样返回原始字节。
func (b Body) Bytes() []byte {
	if b.JSON != nil {
		return b.JSON.Encode(make([]byte, 0, b.JSON.sizeHint()))
	}
	return b.Raw
}

// IsJSON 报告报文体是不是 JSON。
func (b Body) IsJSON() bool { return b.JSON != nil }

// IsEmpty 报告没有报文体。
func (b Body) IsEmpty() bool { return b.JSON == nil && len(b.Raw) == 0 }

// JSONBody 用一棵 JSON 树做报文体。
func JSONBody(n *Node) Body { return Body{JSON: n} }

// StringOf 读一个 JSON 字符串值（带引号的原文）的文字。不是字符串（或解析失败）返回 ""。
// 没有转义时直接引用 raw，不复制：raw 之后不能改。
func StringOf(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return ""
	}
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 && bytes.IndexByte(inner, '"') < 0 {
		return unsafe.String(unsafe.SliceData(inner), len(inner))
	}
	n, err := Parse(raw)
	if err != nil {
		return ""
	}
	return n.Str()
}
