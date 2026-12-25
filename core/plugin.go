// Package core 是通用的 HTTP 转换核心（设计稿 plan-core-sdk.md 第五节）：收请求、按路由挑节点、填凭据、
// 发上游、读回复、按信号重试或换节点、把回复写回客户端。它不懂任何上游，也不懂报文字段的意思：
// 读请求、生成上游请求、读回复、写回复都交给转换器（Entry、Upstream），节点、凭据、调用方由业务包给。
//
// 转换器和核心之间的协议（接口和交换的值）在 SDK 的 rosetta/sdk/plugin；本文件用类型别名引用它们，核心和业务包照旧写 core.Header 等。
// core 只导入标准库、sdk/plugin 和白名单里的第三方包（golang.org/x/net、utls 等，TLS 档案用）。它不导入别的 sdk 包、llm、转换器和业务包
// （scripts/check-layers.sh 检查）。
package core

import "rosetta/sdk/plugin"

// 转换器协议（sdk/plugin/conv.go）。
type (
	Req                   = plugin.Req
	Inspect               = plugin.Inspect
	Client[M, E any]      = plugin.Client[M, E]
	Out                   = plugin.Out
	ClientWriter[E any]   = plugin.ClientWriter[E]
	Upstream[M, E any]    = plugin.Upstream[M, E]
	Once                  = plugin.Once
	Input[M any]          = plugin.Input[M]
	Attempt               = plugin.Attempt
	Transport             = plugin.Transport
	OutRequest            = plugin.OutRequest
	RawEvent              = plugin.RawEvent
	FrameReader           = plugin.FrameReader
	Framer                = plugin.Framer
	UpstreamReader[E any] = plugin.UpstreamReader[E]
	Head                  = plugin.Head
	ErrReply              = plugin.ErrReply
	Verdict               = plugin.Verdict
	Step[E any]           = plugin.Step[E]
	Scope                 = plugin.Scope
	Meter                 = plugin.Meter
	Failure               = plugin.Failure
	Then                  = plugin.Then
	Signal                = plugin.Signal
	SlotKind              = plugin.SlotKind
	Field                 = plugin.Field
	Header                = plugin.Header
	TLSProfile            = plugin.TLSProfile
	Caller                = plugin.Caller
	Credential            = plugin.Credential
	Attrs                 = plugin.Attrs
	Session               = plugin.Session
)

const (
	TransportHTTP      = plugin.TransportHTTP
	TransportWebSocket = plugin.TransportWebSocket
	PerAttempt         = plugin.PerAttempt
	PerRequest         = plugin.PerRequest
	Return             = plugin.Return
	RetrySame          = plugin.RetrySame
	RetryOther         = plugin.RetryOther
	MaxEject           = plugin.MaxEject
	NoSlot             = plugin.NoSlot
	SlotRequired       = plugin.SlotRequired
	SlotOptional       = plugin.SlotOptional
	SlotTransport      = plugin.SlotTransport
	GREASE             = plugin.GREASE
	CodeInvalidRequest = plugin.CodeInvalidRequest
	CodeAPI            = plugin.CodeAPI
	CodeRateLimit      = plugin.CodeRateLimit
	CodeTimeout        = plugin.CodeTimeout
	CodeTooLarge       = plugin.CodeTooLarge
	CodeAuth           = plugin.CodeAuth
)

// ErrNotSent 见 plugin.ErrNotSent。
var ErrNotSent = plugin.ErrNotSent

// NewInput、MidInput 是 sdk/plugin 的两个构造方法（泛型函数不能直接赋给变量，这里包一层）。
func NewInput[M any](raw *Req, decode func() (*M, error)) Input[M] {
	return plugin.NewInput(raw, decode)
}

func MidInput[M any](raw *Req, mid *M) Input[M] {
	return plugin.MidInput(raw, mid)
}

// 工具函数（sdk/plugin）。
var (
	HeaderOf          = plugin.HeaderOf
	IsTransportHeader = plugin.IsTransportHeader
	WithoutHop        = plugin.WithoutHop
	StatusText        = plugin.StatusText
	ParseTime         = plugin.ParseTime
	SendHTTP          = plugin.SendHTTP
	WholeBody         = plugin.WholeBody
)
