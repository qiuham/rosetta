package convert

import (
	"errors"
	"io"
	"sync"
	"time"
)

// 转换器接口（设计稿 5.2）。核心对中间格式只有两个类型参数：M 是中间值，E 是中间事件。
// 大模型应用里它们是 llm/ir.Request 和 llm/ir.Event。核心只搬运，不看里面。
//
// 转换器的方法都是同步的纯函数：不读时钟、不做 IO、不开协程，也不改核心的状态。

// Req 是读全的客户端请求。转换器只读，不改。
type Req struct {
	Method, Path, RawQuery string
	Header                 Header
	Body                   []byte
	// Opts 是这个入口的客户端转换器的选项（客户端的默认值加平台设置，合好、校验过）；只读。
	// 和上游转换器从 Attempt.Opts 读选项对称。核心只转交。
	Opts any
	// Memo 是客户端转换器自己的缓存：Inspect 里放、Decode 里取（例：解析好的 JSON 树，免得整个请求体解析两遍）。
	// 只有客户端转换器读写，核心不看；别的东西都不改。
	Memo any
}

// Inspect 是客户端转换器从请求里只读出的几样东西。
type Inspect struct {
	RouteKey     string // 例：model 字段的值
	StickyKey    string // 例：会话标识；空表示不粘
	Op           string // 操作：空串是对话；例："count_tokens"。核心只转交
	ClientStream bool   // 客户端回复方式：要流式
	Class        string // 请求类别：业务层认的（名字业务层定），核心只转交给上游转换器
	// Reply 是客户端转换器给自己的写者留的回复写法（名字客户端转换器定），核心只转交给 Writer。
	// 例：chat 入口客户端写了 stream_options.include_usage 时是 "usage"（流尾多写一块用量）。
	Reply string
	// Client 是请求里客户端自己说的几样（模型、档位、身份），在 Inspect 里一次读好；核心原样交给 Attempt.Client，下游不再翻原始头和请求体。
	Client ClientInfo
}

// ClientInfo 是从客户端请求里读出的几样，没写的是空串。核心只转交，不改：RouteKey 会被换成选中的候选键，Model 一直是客户端写的名字。
type ClientInfo struct {
	Model      string // 客户端请求的模型名
	Effort     string // 思考档位，照客户端原样，例："high"、"none"
	UserAgent  string // User-Agent 头
	Originator string // originator 头，例："codex-tui"
}

// ClientInfoOf 读请求头 h 里的几样，和请求体里读出的模型名、档位合成一份。
func ClientInfoOf(h Header, model, effort string) ClientInfo {
	return ClientInfo{Model: model, Effort: effort, UserAgent: h.Get("User-Agent"), Originator: h.Get("Originator")}
}

// KeyScope 报告一个节点接不接路由键（节点的 Scope）。实现要不可变、并发安全。
type KeyScope interface {
	Accepts(key string) bool
}

// KeyResolver 是 KeyScope 可选实现的：路由键在这个节点上发给上游的名字；ok 同 Accepts。
// 核心建 Attempt 时调一次，写进 Attempt.Model。
type KeyResolver interface {
	Resolve(key string) (upstream string, ok bool)
}

// Client 是客户端转换器（客户端登记它）：读客户端请求，写客户端回复。和 Upstream（上游转换器）对称。
type Client[M, E any] interface {
	Format() string // 格式名，例："claude"；用来判断客户端和上游是不是同一种格式
	// Inspect 只读几个字段，不建中间值。返回 error 表示客户端的错（回 400），错误文字给客户端看。
	Inspect(r *Req) (Inspect, error)
	// Decode 建中间值。一个请求最多调一次；返回 error 同 Inspect。
	Decode(r *Req) (*M, error)
	// Writer 每次尝试新建一个（上一次尝试没提交时，核心丢掉旧的写者）。ins 是 Inspect 的结果（操作、回复方式、Reply）。
	Writer(ins Inspect) ClientWriter[E]
}

// Operator 是客户端转换器可选实现的：按请求的路径说这是哪种操作（同 Inspect.Op），没实现时都是对话。
// 网关拼路由时用它（例：Claude 的 …/messages/count_tokens 是数 token，能在本地估），所以要只看路径、不看请求体。
type Operator interface {
	Op(path string) string
}

// Model 是模型列表里的一个模型。
type Model struct {
	ID      string
	Created time.Time // 上次拉到它的时刻；没拉过（配置里直接写的模型名）是零值
}

// ModelLister 是客户端转换器可选实现的：把模型清单写成本客户端要的模型列表（客户端设置的 models_paths 上回它）。
type ModelLister interface {
	// ModelList 是模型列表的回复体（JSON）。
	ModelList(models []Model) []byte
	// Match 报告请求头 h 是不是本客户端发的。几个客户端写了同一个模型列表地址时（例 GET /v1/models），
	// 网关用第一个认的；都不认时用声明的默认列表格式。
	Match(h Header) bool
}

// Out 是写者往客户端写的出口。
type Out interface {
	// Head 定回复头。真正写出在第一次 Write 时（或请求结束时还没写过就写出）。
	Head(status int, h Header)
	// Write 写一段并马上冲给客户端。第一次写成功时连回复头一起写出，从这时起算已提交。
	// 客户端断开时返回错误。
	Write(p []byte) error
}

// ClientWriter 写客户端回复。每个方法返回写错误：客户端断开时核心停止这次请求。
type ClientWriter[E any] interface {
	// Head 只在回复直通时调，在第一个 WriteRaw 之前：h 是上游的回复头，已去掉逐跳的头。
	Head(o Out, status int, h Header) error
	Write(o Out, evs []E) error        // 回复走转换
	WriteRaw(o Out, ev RawEvent) error // 回复直通：原始帧照写
	Fail(o Out, f Failure) error       // 没提交：回本格式的错误体，或照原状态、原文
	StreamError(o Out, f Failure) error
	Finish(o Out) error // 正常结束：非流式时在这里拼出整条回复
}

// Upstream 是上游转换器。
type Upstream[M, E any] interface {
	Format() string // 格式名，例："responses"
	// Build 生成上游请求和这次尝试专用的读者。返回 error 表示请求在这种上游表示不了（回客户端 400，不重试）。
	// 要通过中间格式转换就调 in.Request()（核心按需解码一次）；按原文直通/组装就用 in.Raw。
	Build(in Input[M], a *Attempt) (*OutRequest, UpstreamReader[E], error)
}

// Once 是上游转换器可选实现的：某些操作只试一次。查询时还没有凭据；实现要按 op、入口格式判断。
// 只试一次：不 RetrySame、不 RetryOther、不刷新凭据重试、不因这次失败摘除节点；失败原样回，正常计量照记。
type Once interface {
	Once(op, entryFormat string) bool
}

// inputState 是一个客户端请求共享的懒解析状态。Build 按值拿 Input，状态放在指针里。
type inputState[M any] struct {
	once   sync.Once
	decode func() (*M, error)
	mid    *M
	err    error
}

// Input 是 Build 的输入：Raw 是客户端原文（只读）；中间值通过 Request() 懒解析（全局请求一次，结果和错误都缓存）。
// Side 请求用 MidInput 预置中间值，Raw 只有头、没有请求体，也不会调用入口转换器的 Decode。
type Input[M any] struct {
	Raw   *Req
	state *inputState[M]
}

// NewInput 建正常客户端请求的输入：要中间值时调 decode，一个请求最多调一次。
func NewInput[M any](raw *Req, decode func() (*M, error)) Input[M] {
	return Input[M]{Raw: raw, state: &inputState[M]{decode: decode}}
}

// MidInput 建已经预置中间值的输入（业务旁路、测试、devhost）。
func MidInput[M any](raw *Req, mid *M) Input[M] {
	return Input[M]{Raw: raw, state: &inputState[M]{mid: mid}}
}

// Request 返回中间值；第一次调用才执行懒解析。返回值只读，每次尝试自己复制后修改。
func (in Input[M]) Request() (*M, error) {
	if in.state == nil {
		return nil, errors.New("Input 没有中间值状态：请用 NewInput 或 MidInput 构造")
	}
	in.state.once.Do(func() {
		if in.state.decode == nil {
			return
		}
		in.state.mid, in.state.err = in.state.decode()
	})
	if in.state.err == nil && in.state.mid == nil {
		return nil, errors.New("Input 没有可用的中间值")
	}
	return in.state.mid, in.state.err
}

// Attempt 是一次尝试里转换器能看到的东西。没有凭据原文。
type Attempt struct {
	Node         string // 例："cx01"
	NodeAttrs    Attrs  // 节点自己的属性
	RouteAttrs   Attrs  // 路由给的属性；同名时路由的盖节点的
	Opts         any    // 三层合好的选项；转换器用 sdk/opt.Of[T] 取出自己的类型
	Op           string // 同 Inspect.Op
	Class        string // 同 Inspect.Class
	ClientStream bool   // 客户端回复方式
	ClientFormat string // 客户端转换器的格式名
	Harness      string // 客户端目录里的客户端名（例 "agy"）；认不出是空串
	Caller       string // 调用方
	StickyKey    string // 同 Inspect.StickyKey（原值，没拼调用方）
	// Client 同 Inspect.Client。
	Client ClientInfo
	// Model 是发给上游的模型名：节点的 Scope 按路由键解析好的（KeyResolver），转换器直接用，不再映射。
	// 没有路由键（例：查额度）或节点没有 KeyResolver 时是空串。
	Model     string
	N         int       // 第几次尝试，从 1 起
	Marks     []string  // 本转换器上一次信号带回的重试标记
	RequestID string    // 请求编号，整个请求一个
	Start     time.Time // 收到请求的时刻
	Now       time.Time // 这次尝试开始的时刻；转换器自己不读时钟
	BaseURL   string    // 节点地址（Endpoint.BaseURL），例："https://chatgpt.com/backend-api/codex"；转换器可以按它选传输和形状
	// Session 是这条会话（粘性键）在这个节点上的状态（session.go）：上一次成功的尝试里读者给的 Step.Session。
	// 没有粘性键、没记过、换了节点、过期、上一次失败、换了进程时为 nil。只读。
	Session *Session
}

// Transport 是一次尝试用什么发上游。核心不设默认：转换器在 OutRequest.Transport 里必须写一种（零值算转换器写错）。
type Transport uint8

// 两种传输。
const (
	// TransportHTTP：一个 HTTP 请求，回复按 Head.Framer 切成事件。
	TransportHTTP Transport = iota + 1
	// TransportWebSocket：WebSocket（websocket.go）。握手是 GET Path（http→ws、https→wss），握手的头照 Header 的顺序写，
	// Host、Connection、Upgrade、Sec-WebSocket-Version、Sec-WebSocket-Key 由传输填（SlotTransport 占位定位置）；
	// 握手成功后先发 Body（一条文本消息），之后收到的每条消息是一个事件（RawEvent.Frame 是消息内容，Value 是 WSKind），
	// 读者在 Step.Send 里给要再发的消息，Step.Done 说回复读完了（核心发关闭帧、关连接；OutRequest.Keep 时留给同一会话的下一个请求，见 held.go）。
	// 握手回的不是 101 时照 HTTP 的错误回复处理（ReadHead、Classify）。Method、Chunked、UpstreamStream 不用。
	TransportWebSocket
)

// OutRequest 是转换器生成的上游请求。
type OutRequest struct {
	Transport Transport // 必填
	Method    string
	Path      string // 接在节点地址后面，含查询串，例："/responses"
	// Base 不为空时代替节点地址，Path 接在它后面（只在 TransportHTTP 时用）。转换器按 Attempt.BaseURL 算。
	// 例：Codex 的查额度接口 https://chatgpt.com/backend-api/wham/usage 不在节点地址 …/backend-api/codex 下面。
	Base           string
	Header         Header // 按这个顺序交给传输；凭据槽由核心填
	Body           []byte
	Model          string // 实际发给上游的模型名（可选；请求记录和日志用，空时核心用 Attempt.Model）
	Chunked        bool   // 用分块传输：不写 Content-Length
	UpstreamStream bool   // 上游传输方式：要流式回复（HTTP 时）
	// TLS 是 TLS 档案（profile.go）：照官方客户端写 TLS ClientHello；HTTP/1.1 时核心自己写头块，请求头照 Header 的顺序和
	// 大小写写到线上（Host、长度头排在 SlotTransport 占的位置）；谈成 h2 时用 x/net/http2 的标准实现（头的顺序由它定）。
	// nil 时用 Go 标准库（crypto/tls、net/http；HTTP/1.1 的头顺序是标准库的）。连接池按档案的内容分。
	// 一般来自转换器选项的 tls（opt.Base）。
	TLS *TLSProfile
	// Reuse、Keep 只在 TransportWebSocket 时用（留着的连接，held.go）：
	//   - Reuse：不握手，在核心为这条会话留着、借给这次尝试的连接上发 Body（只在 Attempt.Session.Held 时能写；
	//     这时 Path、Header、TLS 不用，读者的 ReadHead 收到的是这条连接当初握手的回复）。
	//   - Keep：这次尝试成功（读者说读完）后不关连接，留给这条会话（调用方、粘性键、节点）的下一个请求；没有粘性键时照旧关。
	Reuse, Keep bool
	// KeepSession 是失败时保留这条会话在节点上的旧状态（仍关掉留着的连接）：用于本该走 WebSocket、这次改走 HTTP 的回退尝试，
	// 让建连失败、超时、非 2xx、流失败等不把会话里的回退状态丢掉。失败时有 Signal.Session 就写新状态，不看这个。
	KeepSession bool
}

// RawEvent 是分帧器切出的一个事件（WebSocket 时是一条消息）。
type RawEvent struct {
	Frame []byte // 原始帧的字节，含换行和注释；WebSocket 时是消息内容（解压后）
	Value any    // 分帧器自己解析出的值（例：*sse.Event），核心不看；WebSocket 时是 WSKind
}

// FrameReader 一个一个地交出事件；读完返回 io.EOF。
type FrameReader interface {
	Next() (RawEvent, error)
}

// Framer 把上游回复的字节流切成事件。由转换器在 ReadHead 里选；核心不懂切法。
type Framer func(r io.Reader) FrameReader

// UpstreamReader 是一次尝试专用的读者，由 Build 交出，带着 Build 的私有状态。
type UpstreamReader[E any] interface {
	// ReadHead 在回复头到达时调一次，不论状态码。
	ReadHead(status int, h Header) Head
	// Feed 收一个事件。out 由核心复用，每次调用前清空。
	Feed(ev RawEvent, out *Step[E])
	// Finish 在上游的回复读完时调。complete=false 表示没见过结束事件（上游截断）。
	Finish(out *Step[E]) (complete bool)
	// Classify 只在非 2xx 时调。流里失败由 Feed 的 Step.Failure、Step.Signal 给。
	Classify(r *ErrReply) Verdict
}

// Head 是 ReadHead 的结果。
type Head struct {
	Framer Framer  // 怎么切回复；nil 时用 WholeBody。WebSocket 时不用（一条消息一个事件）
	Meter  []Meter // 例：Codex 的用量窗口
	// Keep 是能转给客户端的上游回复头的名字（白名单，不分大小写）：回复直通时的回复头、Classify 交出的错误头都只留这些。
	// 例：anthropic-sub 只留 Content-Type、Retry-After 等，不留 Request-Id、Anthropic-Organization-Id。
	// nil 时全转（逐跳的头照旧去掉）；别的转换器暂时这样。读者自己写的头（Step.Header、流里失败的 Failure.Header）不受它管。
	Keep []string
	// Raw 表示这次回复原样写原始帧（Step.Raw、WriteRaw），而不是写中间事件（Step.Events、Write）。
	// 由本次回复的读者在 ReadHead 里按目标 profile/读者类型决定；读 Head.Raw==true 时 Step.Raw 与 Step.Events 必须互斥。
	Raw bool
	// MaxMessage 是 WebSocket 时上游握手回复头声明的单条发出消息上限（字节，0 表示不限）；核心在发之前预判，
	// 超过时调用读者可选的 WSTooLarge 钩子（不把超限消息写出去）。
	MaxMessage int
}

// FailureState 是读者可选的接口：核心在尝试失败（非取消）且读者没有在 Signal.Session 给状态时调用
// FailureSession；返回非 nil 表示失败也要把这份完整会话状态写回（例：响应头已给新 turn-state，随后流截断/
// 读错没走到读者信号）。核心仍按失败关闭借出/留着的连接（forgetHeld 等规则不变）。
type FailureState interface {
	FailureSession() []byte
}

// ErrReply 是上游的非 2xx 回复。Body 最多读 1 MB。
type ErrReply struct {
	Status int
	Header Header
	Body   []byte
}

// Verdict 是 Classify 的结论。
type Verdict struct {
	Signal  Signal
	Failure Failure // 给客户端的错误
}

// Step 是 Feed、Finish 的输出。
type Step[E any] struct {
	// Events 是转成中间格式的事件（Head.Raw==false 时写）。Head.Raw==true 时不得写。
	Events []E
	// Raw 是原样写给客户端的帧（Head.Raw==true 时写）。reader 内部观察的事件不得放进 Step.Events；
	// 也可以改写（例：WebSocket 收到的 JSON 消息写成 SSE 的一段）或不写（例：预热的回复）。
	Raw   []RawEvent
	Flush bool // 可写出：从这个事件起可以写给客户端
	// Content 表示上游已经出现了语义输出（正文、思考或工具调用增量）。不一定同时可写出（例：Chat 的工具调用先攒着）；
	// 核心只在第一次见到时记首字时间。不写的读者（绝大多数）由核心按 Flush 带载荷折算；自己判断的读者同时写 ContentSet=true，
	// 这样明确“这一步不是内容”（例如只带签名的空思考块）不会被 Flush 兜底误算。
	Content    bool
	ContentSet bool
	Failure    *Failure // 流里来了失败事件
	Signal     Signal   // 流里失败时的信号
	Meter      []Meter
	// Header 只在回复直通时用：追加到写给客户端的回复头（回复头写出以前给的才算；例：WebSocket 的用量窗口在消息里，
	// 照 HTTP 时的回复头写给客户端）。
	Header Header
	Send   [][]byte // 只在 WebSocket 时用：处理完这个事件后发给上游的文本消息，按顺序
	Done   bool     // 回复读完了：不再读，接着调 Finish（WebSocket 时核心发关闭帧、关连接；OutRequest.Keep 时留着）
	// Session 不为 nil 时：这次尝试成功完成后记下的会话状态（session.go），覆盖上一次给的。核心存的是这份字节，读者交出后不再改它。
	// 失败时的状态更新走 Signal.Session；这里故意只在成功时记，避免半成品续传状态被截断的尝试落盘。
	Session []byte
}

// Reset 清空 s，留着底层数组再用（核心每读一个事件前调）。
func (s *Step[E]) Reset() {
	clear(s.Events)
	s.Events = s.Events[:0]
	clear(s.Raw)
	s.Raw = s.Raw[:0]
	clear(s.Send)
	s.Send = s.Send[:0]
	s.Header, s.Session = nil, nil
	s.Flush, s.Content, s.ContentSet, s.Failure, s.Signal, s.Meter, s.Done = false, false, false, nil, Signal{}, s.Meter[:0], false
}

// Scope 是计量算到哪。
type Scope uint8

// 计量的范围。
const (
	PerAttempt Scope = iota // 只算这次尝试
	PerRequest              // 算整个请求
)

// Meter 是转换器从回复里取出的一个数。核心只转交给业务包，不懂含义。
type Meter struct {
	Name  string // 例："input_tokens"
	Value int64
	Add   bool // true 累加；false 替换
	Scope Scope
}

// Failure 是给客户端的错误。
type Failure struct {
	Status  int
	Code    string // 错误种类，见下面的 Code 常量；转换器可以用自己的
	Message string
	// Header、Body 不为空时照原状态、原文回（回复直通时上游的错误回复）。
	Header Header
	Body   []byte
	Detail any // 上游转换器给客户端转换器的错误值（例：ir.ErrorInfo），核心不看
}

// 核心自己产生的错误的种类。
const (
	CodeInvalidRequest = "invalid_request" // 客户端的错
	CodeAPI            = "api_error"       // 上游或网关的错
	CodeRateLimit      = "rate_limit"      // 节点都在摘除
	CodeTimeout        = "timeout"         // 上游太久没回
	CodeTooLarge       = "request_too_large"
	CodeAuth           = "authentication" // 调用方认不出
)

// RawFailure 是照上游原状态、原文回给客户端的失败（回复直通、数 token、旁路请求出错时）。
func RawFailure(e *ErrReply) Failure {
	return Failure{Status: e.Status, Header: e.Header, Body: e.Body}
}
