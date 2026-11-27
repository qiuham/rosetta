// Package plugin（名字暂定）是插件和框架之间的协议：转换器要实现的接口（Entry、Upstream、UpstreamReader）、
// 它们交换的值（请求头、上游请求、信号、计量、错误、TLS 档案、凭据），和发请求的小工具（SendHTTP）。
// 实现这些接口的是插件；调用它们的是框架的核心（rosetta/core），核心用类型别名引用这里的类型。
//
// 本包只导入标准库（scripts/check-layers.sh 检查），插件开发者不需要框架主体就能用它（docs/sdk.md）。
package plugin

import (
	"net/http"
	"sort"
	"strings"
	"time"
)

// SlotKind 是请求头里一项是不是凭据槽。
type SlotKind uint8

// 凭据槽的种类（5.2 第 9 条）。
const (
	NoSlot       SlotKind = iota // 普通的头
	SlotRequired                 // 必填：凭据里没有这一项就报错，不发请求
	SlotOptional                 // 可省：凭据里没有这一项就整行不写
	// SlotTransport 是传输管的头（Host、Content-Length 或 Transfer-Encoding）的占位：值由传输写，转换器只定它排第几。
	// 只在带 TLS 档案（OutRequest.TLS）和 WebSocket 握手时起作用；别的时候忽略。
	SlotTransport
)

// Field 是一个请求头或回复头。
type Field struct {
	Name  string // 例："User-Agent"，原样写出
	Value string
	Slot  SlotKind // 凭据槽时 Value 不用，由核心按 Name 从凭据里取；传输占位时 Value 不用
}

// Header 是有序的请求头或回复头，保留大小写和重复项。
type Header []Field

// Get 返回第一个同名项（不分大小写）的值，没有时返回空串。
func (h Header) Get(name string) string {
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			return f.Value
		}
	}
	return ""
}

// Has 报告有没有同名项（不分大小写）。
func (h Header) Has(name string) bool {
	for _, f := range h {
		if strings.EqualFold(f.Name, name) {
			return true
		}
	}
	return false
}

// HeaderOf 把标准库的头换成 Header。标准库的头是映射，原来的顺序已经丢了，这里按名字排序，结果稳定。
func HeaderOf(h http.Header) Header {
	names := make([]string, 0, len(h))
	for k := range h {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make(Header, 0, len(h))
	for _, k := range names {
		for _, v := range h[k] {
			out = append(out, Field{Name: k, Value: v})
		}
	}
	return out
}

// hopHeaders 是不转给客户端的上游回复头：逐跳的头（RFC 9110 7.6.1），和由这一跳重新决定的长度、压缩。
var hopHeaders = []string{"Connection", "Keep-Alive", "Proxy-Connection", "Transfer-Encoding", "Te", "Trailer", "Upgrade",
	"Content-Length", "Content-Encoding"}

// transportHeaders 是传输自己写的请求头。转换器不写它们的值（5.7）。
var transportHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "Keep-Alive", "Proxy-Connection",
	"Te", "Trailer", "Upgrade"}

// IsTransportHeader 报告 name 是不是传输自己写的请求头（不分大小写）。转换器和选项都不能写它们。
func IsTransportHeader(name string) bool {
	for _, k := range transportHeaders {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

// WithoutHop 去掉逐跳的头和由这一跳重新决定的长度、压缩（写给客户端的回复头用）。
func WithoutHop(h Header) Header {
	out := make(Header, 0, len(h))
	for _, f := range h {
		hop := false
		for _, k := range hopHeaders {
			if strings.EqualFold(k, f.Name) {
				hop = true
				break
			}
		}
		if !hop {
			out = append(out, f)
		}
	}
	return out
}

// Only 只留名字在 names 里的头（不分大小写），顺序不变。names 是 nil 时原样返回 h（不复制）。
// 例：Only([]string{"Content-Type"}) 去掉 Request-Id、Cf-Ray，留 Content-Type。
func (h Header) Only(names []string) Header {
	if names == nil {
		return h
	}
	out := make(Header, 0, len(h))
	for _, f := range h {
		for _, k := range names {
			if strings.EqualFold(k, f.Name) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

// StatusText 是状态码的标准文字，例：429 → "Too Many Requests"。转换器不导入 net/http，用它。
func StatusText(code int) string { return http.StatusText(code) }

// ParseTime 解析 HTTP 日期（例：Retry-After 的 "Wed, 21 Oct 2015 07:28:00 GMT"），三种标准写法都认。
func ParseTime(v string) (time.Time, error) { return http.ParseTime(v) }
