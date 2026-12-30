// Package cred（名字暂定）是平台的执行器：号的凭据（令牌、api key、刷新）、取号的身份、拉模型清单。
// 本包定执行器要实现的接口（Executor、Login、ModelLister）、它能看到的号（Account，只读的值）、它能读写的凭据（Store），
// 和执行器共用的小工具（APIKey、GetJSON、MergeHeaders、刷新回复的分类 Reply 等）。
//
// 凭据存在哪、刷新租约、同一个号同时只刷一次、后台什么时候刷，归框架（rosetta/store、rosetta/executor/oauth）：
// 框架实现 Store 和 Tokens，建执行器时注入（Options 里的 Creds、NewTokens）。执行器不导入框架的包。
package cred

// Auth 是号的认证方式。一个平台可能收几种认证方式，按它选转换器。
type Auth string

// 认证方式。
const (
	AuthOAuth  Auth = "oauth"  // 登录得到的令牌，会过期、要刷新。例子：Codex 订阅号
	AuthAPIKey Auth = "apikey" // 固定的 api key，不刷新。例子：Anthropic 官方 key、DeepSeek 的 key
)

// Account 是执行器看到的号：框架从自己的号（rosetta/account.Account）抄出执行器要的几项，按值交进来，执行器改了也不影响框架。
// 凭据不在这里：执行器按 ID 从 Store 取。
// 例子：{ID: cx01, Auth: oauth, BaseURL: "https://chatgpt.com/backend-api/codex"}。
type Account struct {
	Gen  uint64 // 账号世代，异步用量写回时核对。
	ID   string // 号的名字，例 cx01
	Slot string // 用哪个凭据槽位（账号的 inference 槽位）
	Auth Auth   // 认证方式（和 Slot 的 kind 一致）
	// Format 是几种格式的平台（例 deepseek）的号的上游格式（claude、responses 或 chat）；只有一种格式的平台为空。
	Format string
	// BaseURL 是生效的地址：号写了用号的，否则平台设置的，否则平台的默认地址（框架算好，执行器直接用，见 Base）。
	BaseURL string
	Headers map[string]string // 这个号自己的请求头，叠在执行器的身份档案后面（MergeHeaders）；值为空串表示不发
	// Identity 是号对官方客户端身份的覆盖：键 device_id、account_uuid（Claude 订阅号的 metadata.user_id 用）、
	// email（给 key 登录的 Claude Code 补 userEmail 块用）。没写的键用凭据里存的。
	Identity map[string]string
}
