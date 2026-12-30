package cred

import (
	"context"
	"errors"
	"time"
)

// Stored 是一个号存着的凭据（令牌或 api key）。各字段的意思见 docs/host.md 第七节。
// api key 号的 key 存在 AccessToken。
type Stored struct {
	AccessToken  string
	RefreshToken string
	IDToken      string
	AccountID    string    // 上游的账号编号；空表示从 IDToken 读
	ExpiresAt    time.Time // 零值表示从 AccessToken 读
	State        string    // StateOK、StateRelogin、StateNeedsHuman
	ProjectID    string    // Antigravity 的项目编号（Cloud Code 的 project）；空表示第一次用时开通。别的上游为空
	Email        string    // 账号的邮箱，只给人看
	// DeviceID 是装成官方客户端时这个号的设备编号（Claude 订阅号：metadata.user_id 的 device_id，64 位十六进制；
	// 第一次用时随机生成一次存下，之后固定）。导入已有 Claude Code 号时写它的 .claude.json 的 userID。
	DeviceID string
	// OrganizationUUID、OrganizationName 是号所在的组织（Claude 订阅号：/api/oauth/profile 回复的 organization；照 CPA
	// 存下，只给人看）。别的号为空。
	OrganizationUUID string
	OrganizationName string
	// SubscriptionUntil 是订阅到期（续费）时刻，只给人看；零值表示不知道。ChatGPT 号读 id_token 的
	// chatgpt_subscription_active_until（executor/openai FillCredential），导入 sub2api 账号时读 subscription_expires_at。
	// 和令牌那几列一起写（SaveTokens）：新的 id_token 带来新的到期时刻。
	SubscriptionUntil time.Time
	// QueryOAuthRefreshToken、QueryOAuthAccessToken、QueryOAuthExpiresAt 是阿里云 OAuth 授权得到的额度查询凭据
	//（和推理 api key 分开）。
	QueryOAuthRefreshToken string
	QueryOAuthAccessToken  string
	QueryOAuthExpiresAt    time.Time
	UpdatedAt              time.Time     // 存储写
	Version                int64         // 令牌那几列的版本：SaveTokens 每写一次加一，存储写；SaveTokens 拿它比较
	Refreshed              RefreshResult // 上次刷新令牌的结果；只读，框架写
}

// RefreshResult 是一个号上次刷新令牌的结果。例：{At: 10:02, Error: ""} 是 10:02 刷成功；
// {At: 10:00, Error: "连不上刷新地址"} 是 10:00 没刷成。
type RefreshResult struct {
	At    time.Time // 零值表示没刷过
	Error string    // 失败原因（分类后的中文）；空表示成功
}

// 凭据状态。
const (
	StateOK         = "ok"          // 能用
	StateRelogin    = "relogin"     // 令牌已作废，要重新登录
	StateNeedsHuman = "needs_human" // 刷新结果未知，要人工看
)

// ClientIdentity 是号的官方客户端身份几列（Claude 订阅号：设备编号、账号编号、邮箱、组织）。
type ClientIdentity struct {
	DeviceID, AccountID, Email, OrganizationUUID, OrganizationName string
}

// UsageWindow 是上游回复里一个额度窗口的用量（转换器交成计量，sdk/llm.Quotas 认出来；执行器拉清单时顺路读到的也是它）。
// 一个号的窗口按 (Scope, Minutes) 区分。上限都是 100%。
// 例子：{Minutes: 300, UsedPercent: 12, ResetAt: 2026-11-20 03:00}；Antigravity 一组模型的 5 小时窗口
// {Scope: "Gemini Models", Minutes: 300, …}；一个模型的（不知道窗口长度）{Scope: "gemini-4-neon-high", Minutes: 0, …}。
type UsageWindow struct {
	Scope       string  // 管哪些模型：空是整个号；否则是一组模型的名字或一个模型名
	Minutes     int     // 窗口长度：300 是 5 小时，10080 是一周；0 表示上游没说
	UsedPercent float64 // 已用百分比
	ResetAt     time.Time
}

// Usage 是一个账号一个窗口的用量。
type Usage struct {
	Gen     uint64 // 写回时校验账号世代，0 表示不指定。
	Account string
	UsageWindow
	SeenAt time.Time // 从哪个时刻的回复里看到的
}

// ErrConflict 是 SaveTokens 时库里的凭据已被别人改过（Version 对不上），要重读。
var ErrConflict = errors.New("别的进程刚改过，要重读")

// Store 是执行器能用的凭据存取，框架实现（rosetta/store.Store 满足它）。
type Store interface {
	// Credential 读号 account 的凭据。
	Credential(ctx context.Context, account string) (Stored, error)
	// SaveTokens 只写令牌那几列，一个事务写完，成功才返回 nil；拿 c.Version 比较，库里已被别人改过时返回 ErrConflict。
	SaveTokens(ctx context.Context, account string, c Stored) error
}
