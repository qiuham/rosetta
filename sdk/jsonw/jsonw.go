// Package jsonw 是 JSON 写出器的小工具：直接往字节缓冲写，不建中间对象（设计稿 plan-core-sdk.md 8.1）。
// 键名由调用方预先写好；值里的字符串用 AppendQuoted 转义。
package jsonw

import (
	"unicode/utf8"
	"unsafe"
)

const hexDigits = "0123456789abcdef"

// AppendQuoted 把 s 写成 JSON 字符串（带引号）。只转义必须转义的字符，不转义 HTML 字符；坏的 UTF-8 换成 U+FFFD。
func AppendQuoted(dst []byte, s string) []byte {
	dst = append(dst, '"')
	dst = AppendEscaped(dst, s)
	return append(dst, '"')
}

// AppendQuotedBytes 同 AppendQuoted，文字是字节 b。b 在调用期间不能改（不复制成 string）。
func AppendQuotedBytes(dst, b []byte) []byte {
	return AppendQuoted(dst, unsafe.String(unsafe.SliceData(b), len(b)))
}

// AppendEscaped 把 s 转义后追加到 dst，不加引号。转义规则同 AppendQuoted。
// 坏的 UTF-8 字节换成 \ufffd（U+FFFD），和 encoding/json 一样：写出的 JSON 一定是合法的 UTF-8。
// 用来把几段文字拼成一个 JSON 字符串。例子：'"' + AppendEscaped("a\n") + 原文字符串去掉引号的部分 + '"'。
func AppendEscaped(dst []byte, s string) []byte {
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= utf8.RuneSelf {
			r, size := utf8.DecodeRuneInString(s[i:])
			if r != utf8.RuneError || size != 1 {
				i += size - 1
				continue
			}
			dst = append(dst, s[start:i]...)
			dst = append(dst, `\ufffd`...)
			start = i + 1
			continue
		}
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		dst = append(dst, s[start:i]...)
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
		}
		start = i + 1
	}
	return append(dst, s[start:]...)
}

// AppendKey 写 `,"k":`；first 为真时不写逗号。k 是调用方写死的键名，不用转义（例 "model"）。
// 以前 responses、chat、schema、antigravity 各有一份（v0.1.9 合成一处）。
func AppendKey(dst []byte, first bool, k string) []byte {
	if !first {
		dst = append(dst, ',')
	}
	dst = append(dst, '"')
	dst = append(dst, k...)
	return append(dst, '"', ':')
}

// AppendStr 写 `,"k":"v"`（v 转义）。
func AppendStr(dst []byte, k, v string) []byte {
	return AppendQuoted(AppendKey(dst, false, k), v)
}
