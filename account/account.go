// Package account 放业务各包共用的账号类型。它只 import SDK 的 rosetta/sdk/cred（认证方式、交给执行器的号）。
// 以前在 core 包里；core 这个名字让给了新核心（设计稿 plan-core-sdk.md 4.3、4.4）。
package account

import (
	"rosetta/sdk/cred"
	"rosetta/sdk/llm"
)

// Auth 是号的认证方式（cred.Auth 的别名）。
type Auth = cred.Auth

// 认证方式。
const (
	AuthOAuth  = cred.AuthOAuth
	AuthAPIKey = cred.AuthAPIKey
)

// Billing 是账号的计费方式（订阅套餐 / 按量计费）；和 Auth 正交。
type Billing = llm.Billing

const (
	BillingSubscription = llm.BillingSubscription
	BillingMetered      = llm.BillingMetered
)

// Account 是数据库里的一个号（rosetta account add 或管理网页加的），业务各包用的样子。凭据不在这里：执行器按 ID 去数据库取。
// 一个号一份完整配置（用户 11-26 定，照 CPA 的认证文件）：平台、认证方式、地址、代理、选项都在号上。
// 例子：{ID: cx01, Platform: openai, Auth: oauth, BaseURL: "https://chatgpt.com/backend-api/codex"}。
type Account struct {
	ID       string // 号的名字，数据库里唯一
	Platform string // 平台（上游服务商）的名字，例 openai
	Preset   string // 产品/接入入口预设（可选），例 bailian_token_plan
	// InferenceSlot 是这个号用于推理的凭据槽位（预设里唯一带 inference 能力的槽位）。
	InferenceSlot string
	Auth          Auth    // 认证方式（由 inference 槽位的 kind 决定）
	Billing       Billing // 计费方式：subscription / metered
	// Format 是几种格式的平台（例 deepseek）的号的上游格式（claude、responses 或 chat）；只有一种格式的平台为空。
	Format string
	// BaseURL 是生效的地址：号写了用号的，否则平台设置的，否则平台的默认地址（组装根算好，执行器直接用）。
	BaseURL string
	// Proxy 是这个号所有请求走的代理（对话、刷新、取身份、拉清单）；空表示不走代理（照环境变量）。例 socks5://127.0.0.1:1080。
	Proxy string
	// Options 是号的设置（第 3 层，YAML 或 JSON 文本），和平台设置的选项同一套加载；空表示都用上层的。
	Options string
	Headers map[string]string // 这个号自己的请求头（account add --header），叠在选项的 headers 后面；值为空串表示不发
	// Identity 是账号层对官方客户端身份的覆盖（数据库，网页可改）：键 device_id、account_uuid（Claude 订阅号的
	// metadata.user_id 用）、email（给 key 登录的 Claude Code 补 userEmail 块用）。没写的键用自动的值（凭据里存的）。
	Identity map[string]string
	// Gen 是账号的世代（新核心的节点世代）：数据库分配的递增序号，同一个编号删了又加，世代就变。
	Gen uint64
	// MaxConcurrency 是这个号自己的并发上限（数据库，rosetta account set --max-concurrency）；0 表示用配置的默认值。
	MaxConcurrency int
	// Paused 是人工暂停的号（store.Account.Paused）：在快照里，但不挑它接请求；刷新、查额度、拉清单照做。
	Paused bool
	// DisableCooling 为真时这个号失败照常换号/重试，但不记冷却（账号层开关）。
	DisableCooling bool
}

// View 是交给执行器的号（cred.Account）：执行器要的几项，按值抄。
func (a Account) View() cred.Account {
	return cred.Account{ID: a.ID, Gen: a.Gen, Slot: a.InferenceSlot, Auth: a.Auth, Format: a.Format, BaseURL: a.BaseURL, Headers: a.Headers, Identity: a.Identity}
}
