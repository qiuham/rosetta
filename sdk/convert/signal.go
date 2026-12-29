package convert

import "time"

// Then 是信号说的下一步。
type Then uint8

// 下一步的三种。
const (
	Return     Then = iota // 把错误回给客户端
	RetrySame              // 同一节点再试
	RetryOther             // 换节点再试
)

// Kind 是信号的通用语义大类。核心和业务层只认它，不解析 Reason 字符串（Reason 仍记日志、规则名和计数）。
type Kind string

// 信号的通用语义大类。
const (
	KindRateLimit      Kind = "rate_limit"      // 限流、临时过载
	KindQuota          Kind = "quota"           // 额度窗口用完
	KindAuth           Kind = "auth"            // 凭据不可用，要刷新或重新登录
	KindCapacity       Kind = "capacity"        // 上游容量/连接等临时问题
	KindModelMissing   Kind = "model_missing"   // 这个号不支持这个模型
	KindDisabled       Kind = "disabled"        // 号被上游停用
	KindTransport      Kind = "transport"       // 网络/传输错误
	KindProtocol       Kind = "protocol"        // 上游协议错误
	KindInvalidRequest Kind = "invalid_request" // 客户端的错
)

// Signal 是上游转换器把上游错误翻成的通用决定（设计稿 5.4）。
type Signal struct {
	Then              Then
	Times             int           // RetrySame 时同一节点最多再试几次（按 Reason 分开数），例：1
	Wait              time.Duration // 再试前等多久，例：Retry-After 给的 2 秒；比 RetryPolicy.MaxWait 长时不等，摘除到那时、换节点
	EjectUntil        time.Time     // 零值表示不摘除
	OnlyKey           bool          // 摘除只针对本次路由键（模型），不摘整个节点
	Kind              Kind          // 通用语义大类；空表示没有分类
	BackoffBase       time.Duration // 非零表示按连续失败次数指数退避，EjectUntil 只是核心本地用的临时摘除
	BackoffMax        time.Duration // 退避时长上限
	CredentialInvalid bool          // 凭据失效：调 Credentials.Invalid，等新凭据
	Marks             []string      // 下一次尝试交给同一个转换器的标记，例："strip_thinking"
	Reason            string        // 日志和记录用，也是 Times 的计数键，例："usage_limit"
	// Session 是失败时也要记下的会话状态（nil 表示不更新；失败被取消时不写）。成功时的状态仍走 Step.Session。
	// 转换器自己负责完整编码，写了以后不再改。
	Session []byte
	// Exhausted 是 RetrySame 次数/预算用完后改用的信号（可选；只用一次，例 WebSocket 流错误重试耗尽改走 HTTP）。
	Exhausted *Signal
}

// MaxEject 是一次摘除的上限：8 天。
const MaxEject = 8 * 24 * time.Hour
