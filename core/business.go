package core

import (
	"context"
	"net/http"
	"time"

	"rosetta/sdk/convert"
)

// 业务包实现的接口。核心不知道调用方、凭据、记录怎么存。

// Callers 认调用方。认不出时返回 *Failure（例：401），核心用入口转换器写出。
type Callers interface {
	// Lookup 认出调用方。e 是请求进来的入口：业务包按它的选项读密钥（例：客户端设置的 key_from）。
	Lookup(r *http.Request, e *Entry) (Caller, *Failure)
}

// Credentials 给节点的凭据（设计稿 5.6）。
type Credentials interface {
	// Get 取当前凭据。取不到时返回 *CredError，核心按它摘除节点、换节点。
	Get(ctx context.Context, node string, gen uint64) (Credential, error)
	// Invalid 报告这一版凭据失效。同一节点、同一世代、同一版本只真的刷新一次，别的调用一起等。
	Invalid(ctx context.Context, node string, gen, version uint64) InvalidResult
}

// InvalidKind 是刷新的四类结果。
type InvalidKind uint8

// 刷新的四类结果。
const (
	Fresh     InvalidKind = iota // 拿到新版凭据：用新版重试同一节点
	Later                        // 暂时拿不到：换节点；节点摘除到 RetryAfter
	Relogin                      // 要人工重新登录：换节点；节点摘除到 RetryAfter（零值时 8 天）
	NoRefresh                    // 这种凭据不刷新：换节点；节点摘除到 RetryAfter（零值时 8 天）
)

// InvalidResult 是 Invalid 的结果。
type InvalidResult struct {
	Kind       InvalidKind
	Cred       Credential // Kind == Fresh 时有
	RetryAfter time.Time  // 摘除到这个时刻
	Reason     string     // 日志用
}

// CredError 是 Get 取不到凭据。核心把节点摘除到 Until，换节点。
type CredError struct {
	Kind    InvalidKind // Later、Relogin
	Until   time.Time
	Failure Failure // 没有别的节点时给客户端的错误
	Err     error   // 原因，只进日志
	// SignalKind、Reason 是给核心信号用的语义和原因（空时按凭据不可用：KindAuth / "credential"）。
	// 并发满这类暂时发不出去的原因用 KindCapacity / "concurrency"，不要冒充鉴权失败。
	SignalKind convert.Kind
	Reason     string
}

func (e *CredError) Error() string { return e.Err.Error() }
func (e *CredError) Unwrap() error { return e.Err }

// Outcome 是请求的结局（5.2 第 7 条）。
type Outcome uint8

// 请求的结局。
const (
	Completed    Outcome = iota // 正常完成
	Failed                      // 回了错误（没提交时的错误回复）
	Truncated                   // 上游截断（已提交以后）
	StreamFailed                // 上游流里报错（已提交以后）
	Disconnected                // 客户端断开
)

// Record 是一个请求的收尾记录，交给业务包。
type Record struct {
	RequestID string
	Caller    Caller
	Route     Route
	RouteKey  string
	Model     string // 最后一次尝试实际发给上游的模型名（转换器在 OutRequest.Model 给的；空时业务包按 RouteKey 算）
	Class     string // 请求类别（Inspect.Class）
	Node      string // 最后一次尝试的节点
	Gen       uint64 // 最后一次尝试的节点世代
	Attempts  int
	Status    int // 回给客户端的状态码；客户端断开时 0
	Outcome   Outcome
	Start     time.Time
	Duration  time.Duration
	Meters    []Meter // PerRequest 的计量
	Opts      any     // 最后一次尝试的节点选项
	// Transport 是客户端要的回复方式：http（一次回完）、sse（流式）。照 sub2api 请求记录的 request_type（sync、stream、ws_v2），
	// 记的是客户端这一侧（用户 11-29 定）。入口还不收 WebSocket，所以没有 ws。
	Transport string
	// UpstreamTransport 是最后一次尝试怎么连的上游：http、sse、ws；没发出去时为空。查 502 用（例：上次的 502 出在连 OpenAI 的 WebSocket 上）。
	UpstreamTransport string
	// Fail、Events 只在请求没正常完成（Outcome 不是 Completed）时有：Fail 是最后一次失败的原因（Signal.Reason，例 empty_body）；
	// Events 是最后一次尝试收到的消息种类（SSE 的 event 名或 JSON 顶层的 type，前 24 条，空格隔开），不含内容。
	// 例：Fail empty_body、Events "response.created response.in_progress response.completed"。
	Fail   string
	Events string
	// FirstTokenMS 是从收到请求到上游第一个语义内容块的时间（毫秒）。只在成功的流式对话请求里有：客户端要流式、
	// 上游确实按流式回、Outcome 是 Completed；非流式、失败时为 nil。
	FirstTokenMS *int64
}

// Reporter 接收核心产生的事实：摘除、计量、请求记录、日志。都不能阻塞。
type Reporter interface {
	Eject(node string, gen uint64, until time.Time, reason string)
	Meter(node string, gen uint64, ms []Meter) // 每次尝试 ReadHead 交出的 PerAttempt 计量
	Record(r Record)
	// Log 写一行日志。kv 是成对的键值。
	Log(level int, msg string, kv ...any)
}

// EjectInfo 是一次摘除的完整信息：key 为空表示摘整个节点；非空表示只摘这个路由键（模型）。
// Kind 是 sdk/convert 里的语义大类；BackoffBase/Max 非零时由业务层按连续冷却次数算退避时长。
type EjectInfo struct {
	Key                     string
	Until                   time.Time
	Reason                  string
	Kind                    string
	BackoffBase, BackoffMax time.Duration
}

// ScopedEjector 是 Reporter 可选实现的扩展：按路由键摘除、带语义分类和退避。业务包实现了它，核心优先调它。
type ScopedEjector interface {
	EjectScoped(node string, gen uint64, info EjectInfo)
}

// 日志级别，和 log/slog 的数值一样。
const (
	LevelDebug = -4
	LevelInfo  = 0
	LevelWarn  = 4
	LevelError = 8
)

// Explainer 可选：业务包改写核心自己产生的错误文字（核心不知道“账号”“模型”这些词）。
// kind 是下面的 Explain 常量；f 是核心写好的错误，改完返回。
type Explainer interface {
	Explain(kind string, f Failure, x ExplainInfo) Failure
}

// ExplainInfo 是改写错误文字时可以用的事实。
type ExplainInfo struct {
	RequestID string
	Pool      string
	RouteKey  string
	Until     time.Time   // ExplainAllEjected 时：最早恢复的时刻
	Cred      InvalidKind // ExplainCredential 时：凭据为什么不可用
	Now       time.Time
}

// 核心自己产生的错误的种类，Explainer 用。
const (
	ExplainNoRoute     = "no_route"     // 没有路由接这个路由键
	ExplainNoNode      = "no_node"      // 池里一个节点都没有
	ExplainAllEjected  = "all_ejected"  // 节点都在摘除
	ExplainNoAvailable = "no_available" // 节点都排除了，又没有真实的上游错误可回
	ExplainNetwork     = "network"      // 连不上上游
	ExplainCredential  = "credential"   // 凭据取不到
)
