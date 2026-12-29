// Package core 是通用的 HTTP 转换核心（设计稿 plan-core-sdk.md 第五节）：收请求、按路由挑节点、填凭据、
// 发上游、读回复、按信号重试或换节点、把回复写回客户端。它不懂任何上游，也不懂报文字段的意思：
// 读请求、生成上游请求、读回复、写回复都交给转换器（Entry、Upstream），节点、凭据、调用方由业务包给。
//
// 转换器和核心之间的协议（接口和交换的值）在 SDK 的 rosetta/sdk/convert；本文件用类型别名引用它们，核心和业务包照旧写 core.Header 等。
// core 只导入标准库、sdk/convert 和白名单里的第三方包（golang.org/x/net、utls 等，TLS 档案用）。它不导入别的 sdk 包、llm、转换器和业务包
// （scripts/check-layers.sh 检查）。
package core

import "rosetta/sdk/convert"

// 转换器协议（sdk/convert/conv.go）。
type (
	Req                   = convert.Req
	Inspect               = convert.Inspect
	Client[M, E any]      = convert.Client[M, E]
	Out                   = convert.Out
	ClientWriter[E any]   = convert.ClientWriter[E]
	Upstream[M, E any]    = convert.Upstream[M, E]
	Once                  = convert.Once
	Input[M any]          = convert.Input[M]
	Attempt               = convert.Attempt
	Transport             = convert.Transport
	OutRequest            = convert.OutRequest
	RawEvent              = convert.RawEvent
	FrameReader           = convert.FrameReader
	Framer                = convert.Framer
	UpstreamReader[E any] = convert.UpstreamReader[E]
	Head                  = convert.Head
	ErrReply              = convert.ErrReply
	Verdict               = convert.Verdict
	Step[E any]           = convert.Step[E]
	Scope                 = convert.Scope
	Meter                 = convert.Meter
	Failure               = convert.Failure
	Then                  = convert.Then
	Signal                = convert.Signal
	SlotKind              = convert.SlotKind
	Field                 = convert.Field
	Header                = convert.Header
	TLSProfile            = convert.TLSProfile
	Caller                = convert.Caller
	Credential            = convert.Credential
	Attrs                 = convert.Attrs
	Session               = convert.Session
)

const (
	TransportHTTP      = convert.TransportHTTP
	TransportWebSocket = convert.TransportWebSocket
	PerAttempt         = convert.PerAttempt
	PerRequest         = convert.PerRequest
	Return             = convert.Return
	RetrySame          = convert.RetrySame
	RetryOther         = convert.RetryOther
	MaxEject           = convert.MaxEject
	NoSlot             = convert.NoSlot
	SlotRequired       = convert.SlotRequired
	SlotOptional       = convert.SlotOptional
	SlotTransport      = convert.SlotTransport
	GREASE             = convert.GREASE
	CodeInvalidRequest = convert.CodeInvalidRequest
	CodeAPI            = convert.CodeAPI
	CodeRateLimit      = convert.CodeRateLimit
	CodeTimeout        = convert.CodeTimeout
	CodeTooLarge       = convert.CodeTooLarge
	CodeAuth           = convert.CodeAuth
)

// ErrNotSent 见 convert.ErrNotSent。
var ErrNotSent = convert.ErrNotSent

// NewInput、MidInput 是 sdk/convert 的两个构造方法（泛型函数不能直接赋给变量，这里包一层）。
func NewInput[M any](raw *Req, decode func() (*M, error)) Input[M] {
	return convert.NewInput(raw, decode)
}

func MidInput[M any](raw *Req, mid *M) Input[M] {
	return convert.MidInput(raw, mid)
}

// 工具函数（sdk/convert）。
var (
	HeaderOf          = convert.HeaderOf
	IsTransportHeader = convert.IsTransportHeader
	WithoutHop        = convert.WithoutHop
	StatusText        = convert.StatusText
	ParseTime         = convert.ParseTime
	SendHTTP          = convert.SendHTTP
	WholeBody         = convert.WholeBody
)
