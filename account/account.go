// Package account 放业务各包共用的账号类型。它只 import SDK 的 rosetta/sdk/cred（认证方式、交给执行器的号）。
// 以前在 core 包里；core 这个名字让给了新核心（设计稿 plan-core-sdk.md 4.3、4.4）。
package account

import "rosetta/sdk/cred"

// Auth 是号的认证方式（cred.Auth 的别名）。
type Auth = cred.Auth

// 认证方式。
const (
	AuthOAuth  = cred.AuthOAuth
	AuthAPIKey = cred.AuthAPIKey
)

// Account 是数据库里的一个号（rosetta account add 或管理网页加的），业务各包用的样子。凭据不在这里：执行器按 ID 去数据库取。
// 一个号一份完整配置（用户 11-26 定，照 CPA 的认证文件）：插件、认证方式、地址、代理、优先级、选项都在号上。
// 例子：{ID: cx01, Plugin: codex, Auth: oauth, BaseURL: "https://chatgpt.com/backend-api/codex"}。
type Account struct {
	ID     string // 号的名字，数据库里唯一
	Plugin string // 插件名（登记表 reg.Plugin），例 openai
	Auth   Auth   // 认证方式
	// Format 是几种格式的插件（例 deepseek）的号的上游格式（claude、responses 或 chat）；只有一种格式的插件为空。
	Format string
	// Platform 是号的平台（平台目录里的平台名，例 deepseek）；插件只有一个平台时可以为空。
	// 它只管网页显示和号没写地址时的默认地址。
	Platform string
	// BaseURL 是生效的地址：号写了用号的，否则插件设置的，否则插件的默认地址（组装根算好，执行器直接用）。
	BaseURL string
	// Proxy 是这个号所有请求走的代理（对话、刷新、取身份、拉清单）；空表示不走代理（照环境变量）。例 socks5://127.0.0.1:1080。
	Proxy string
	// Options 是号的设置（第 3 层，YAML 或 JSON 文本），和插件的选项同一套加载；空表示都用上层的。
	Options string
	Headers map[string]string // 这个号自己的请求头（account add --header），叠在选项的 headers 后面；值为空串表示不发
	// Identity 是账号层对官方客户端身份的覆盖（数据库，网页可改）：键 device_id、account_uuid（Claude 订阅号的
	// metadata.user_id 用）、email（给 key 登录的 Claude Code 补 userEmail 块用）。没写的键用自动的值（凭据里存的）。
	Identity map[string]string
	// Gen 是账号的世代（新核心的节点世代）：加号的时刻（毫秒）。同一个编号删了又加，世代就变。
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
	return cred.Account{ID: a.ID, Auth: a.Auth, Format: a.Format, BaseURL: a.BaseURL, Headers: a.Headers, Identity: a.Identity}
}
