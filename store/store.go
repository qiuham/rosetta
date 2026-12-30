// Package store 定运行时数据的存取接口（六边形里的端口）：账号、凭据、冷却、版本号和模型清单、
// 用量、请求记录、客户端 key。实现在子包：store/sqlite。以后加 PostgreSQL 也放子包，
// 跑同一套接口契约测试（store/storetest）。
//
// 这里不认识任何格式和厂商。令牌只是字符串，本包和实现都不打印它。
// 时刻在数据库里存 unix 毫秒；零值时刻表示“不知道”。
package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"rosetta/sdk/cred"

	"rosetta/account"
)

// Store 是存取接口。实现要并发安全；同一个数据库可能同时被 rosetta serve 和命令行打开。
type Store interface {
	// Revision 是账号、key、用户和路由规则的修订号：加删号、加删 key、改 key 的主人、加删改用户、改路由规则都加一（改密码、会话不加）。
	// 服务每个请求查一次，变了才重读账号和 key（RosterLoader）并重拼快照。
	Revision(ctx context.Context) (int64, error)

	// AddAccount 在一个事务里加账号和它的凭据。平台必填；编号已有时返回 ErrExists。
	AddAccount(ctx context.Context, a Account, c Credential) error
	// DeleteAccount 删账号，连同它的凭据、冷却、模型清单、用量。没有时返回 ErrNotFound。
	DeleteAccount(ctx context.Context, id string) error
	// Accounts 是全部账号，按加入的先后。
	Accounts(ctx context.Context) ([]Account, error)

	// Credential 取一个账号的主凭据（槽位 primary）。没有时返回 ErrNotFound。
	Credential(ctx context.Context, account string) (Credential, error)
	// Credentials 取一个账号的全部凭据槽位，按槽位名排序；主凭据总在里面。
	Credentials(ctx context.Context, account string) ([]CredentialBinding, error)
	// CredentialSlot 取一个账号指定槽位的凭据；没有时返回 ErrNotFound。
	CredentialSlot(ctx context.Context, account, slot string) (CredentialBinding, error)
	// SaveTokens 在一个事务里只改写主凭据的令牌那几列：AccessToken、RefreshToken、IDToken、AccountID、ExpiresAt、State，
	// 主凭据带了 SubscriptionUntil 时同步写订阅快照；UpdatedAt 由实现写，Version 加一。不碰 ProjectID、Email：刷新令牌和
	// 开通项目可能同时发生，整行覆盖会把对方刚写的盖掉（plan-antigravity.md 4.5）。
	// 比较并交换：库里的 Version 等于 c.Version 才写，不等时返回 ErrConflict（别的进程刚改过，调用方重读）。
	// 例子：交班时旧进程刷新成功写了第 4 版，新进程拿着第 3 版写 relogin，回 ErrConflict，不盖掉新令牌。
	// 账号没有时返回 ErrNotFound。
	SaveTokens(ctx context.Context, account string, c Credential) error
	// SaveSlotCredential 写一个附属凭据槽位（没有就加、有就换令牌），State 写 ok，Version 加一；账号没有时返回 ErrNotFound。
	SaveSlotCredential(ctx context.Context, account, slot, kind string, c Credential) error
	// ReplaceSlotCredential 只在库里这个槽位的 refresh token 仍是 fromRefreshToken 时写回刷新后的令牌（避免在途查询复活
	// 已解除/重新授权的凭据）。返回是否写入；槽位或 token 变了返回 false，不报错。
	ReplaceSlotCredential(ctx context.Context, account, slot, fromRefreshToken, refreshToken, accessToken string, expiresAt time.Time) (bool, error)
	// DeleteSlotCredential 删掉一个附属凭据槽位，并在同一事务里清掉来源是这个槽位的用量、套餐和订阅到期；账号没有时返回 ErrNotFound。
	DeleteSlotCredential(ctx context.Context, account, slot string) error
	// AcquireRefreshLease 抢一个账号的刷新租约，到 until 为止。没人持有、原持有者的租约已过 now、或持有者就是 holder 时
	// 抢到（返回 true）。同一个数据库的几个进程（交班时新旧两个）同一时刻只有一个能刷新同一个号。
	// 例子：新旧进程同时发现 cx01 快过期，一个抢到去刷，另一个等它刷完重读凭据。账号没有时返回 ErrNotFound。
	AcquireRefreshLease(ctx context.Context, account, holder string, now, until time.Time) (bool, error)
	// ReleaseRefreshLease 放掉 holder 持有的租约（主槽位）。不是它持有的不动，也不报错。
	ReleaseRefreshLease(ctx context.Context, account, holder string) error
	// AcquireCredentialLease 和 AcquireRefreshLease 一样，但按（账号、凭据槽位）抢租约：附属 OAuth 槽位刷新令牌时和主凭据分开。
	AcquireCredentialLease(ctx context.Context, account, slot, holder string, now, until time.Time) (bool, error)
	// ReleaseCredentialLease 放掉指定槽位的租约。不是它持有的不动，也不报错。
	ReleaseCredentialLease(ctx context.Context, account, slot, holder string) error
	// SaveRefreshResult 记下一个号这次刷新令牌的结果（只改这两列，不加 Version）。SaveTokens 写 StateOK 时清掉失败原因：
	// 新令牌到了（刷新成功、重新登录、重新导入），旧的失败不再算数。账号没有时返回 ErrNotFound。
	SaveRefreshResult(ctx context.Context, account string, r RefreshResult) error
	// SaveProjectID 只改写项目编号一列（Antigravity 开通项目后写回）。账号没有时返回 ErrNotFound。
	SaveProjectID(ctx context.Context, account, projectID string) error
	// SaveClientIdentity 只改写官方客户端身份那几列（ClientIdentity 里非空的项；空串的不改）。
	// 不加 Version（和 SaveProjectID 一样，不跟刷新令牌抢）。例子：Claude 订阅号第一次用时生成 device_id、从官方接口取到
	// 账号编号、邮箱、组织后写回。账号没有时返回 ErrNotFound。
	SaveClientIdentity(ctx context.Context, account string, id ClientIdentity) error
	// UpdateAccount 改号的设置（ch 里非 nil 的项；平台和认证方式不能改），修订号加一。账号没有时返回 ErrNotFound。
	// 管理网页的“设置”和 rosetta account set 用它。
	// 计费方式或产品预设变了时，同一个事务里删掉账号存下的额度快照和套餐名。
	// RenameTo 不为 nil 且和 id 不同时在同一个事务里改名：账号、凭据、额度、冷却、模型清单、请求记录和路由规则里的账号目标
	// 一起换到新名字；新名字已有返回 ErrExists。
	// MaxConcurrency、Enabled 也在同一个事务里写：Enabled 为真是人工启用（一起清掉停用原因和冷却），为假是人工停用。
	UpdateAccount(ctx context.Context, id string, ch AccountChange) error
	// SetAccountIdentity 改账号层的身份覆盖（Account.Identity，整个换；nil 或空表示都用自动的值），修订号加一。
	// 账号没有时返回 ErrNotFound。管理网页第 3 步的表单用它。
	SetAccountIdentity(ctx context.Context, id string, identity map[string]string) error
	// SetAccountMaxConcurrency 改账号自己的并发上限（Account.MaxConcurrency；0 表示用配置的 limits.account_concurrency），
	// 修订号加一。负数报错。账号没有时返回 ErrNotFound。
	SetAccountMaxConcurrency(ctx context.Context, id string, n int) error
	// SetAccountEnabled 启用或停用账号，修订号加一。停用时写原因（Account.DisabledReason）；启用时清掉原因。
	// 账号没有时返回 ErrNotFound。冷却不在这里撤：启用的命令和管理接口用 EnableAccount（一起撤冷却）。
	SetAccountEnabled(ctx context.Context, id string, enabled bool, reason string) error
	// DisableAccount 停用世代是 gen 的账号，写原因，修订号加一。上游说号被停用时用它：请求发出以后号可能删了又加，
	// 世代对不上（或账号没有）时什么都不改，返回 ErrNotFound。gen 为 0 表示不指定。
	DisableAccount(ctx context.Context, id string, gen uint64, reason string) error

	// RoutingRules 是全部模型路由规则，按 Position、ID 排序。
	RoutingRules(ctx context.Context) ([]RoutingRule, error)
	// SaveRoutingRule 补默认值、查写法（RoutingRule.Normalize）以后新增或改写一条路由规则，修订号加一。
	// ID 为 0 时新增并把新编号写回；改写不存在的编号回 ErrNotFound，Pattern 重复回 ErrExists。
	SaveRoutingRule(ctx context.Context, r *RoutingRule) error
	// DeleteRoutingRule 删一条路由规则，修订号加一。没有时返回 ErrNotFound。
	DeleteRoutingRule(ctx context.Context, id int64) error
	// ReorderRoutingRules 按 ids 的先后写规则的 Position（0 起），修订号加一；ids 必须是现在全部规则的编号，否则回 ErrNotFound。
	ReorderRoutingRules(ctx context.Context, ids []int64) error

	// AddKey 加客户端 key。名字或 sha256 已有时返回 ErrExists；k.User 不存在时返回 ErrNotFound。
	AddKey(ctx context.Context, k Key) error
	// SetKeyUser 把 key 改归到另一个用户。key 或用户不存在时返回 ErrNotFound。
	SetKeyUser(ctx context.Context, name, user string) error
	// DeleteKey 删客户端 key。没有时返回 ErrNotFound。
	DeleteKey(ctx context.Context, name string) error
	// Keys 是全部客户端 key，按名字排序。
	Keys(ctx context.Context) ([]Key, error)

	// AddUser 加用户。名字已有时返回 ErrExists。CreatedAt 为零时由实现写现在。
	AddUser(ctx context.Context, u User) error
	// UpdateUser 改用户的管理员标记、启用、备注（nil 的字段不改）。去掉管理员标记或停用时删掉他的全部会话。
	// 没有时返回 ErrNotFound。
	UpdateUser(ctx context.Context, name string, ch UserChange) error
	// SetPassword 改密码哈希，写 PasswordAt，清掉错误次数和锁，删掉他的全部会话。没有时返回 ErrNotFound。
	SetPassword(ctx context.Context, name, hash string, at time.Time) error
	// DeleteUser 删用户，连同他的 key 和会话。没有时返回 ErrNotFound。
	DeleteUser(ctx context.Context, name string) error
	// User 取一个用户。没有时返回 ErrNotFound。
	User(ctx context.Context, name string) (User, error)
	// Users 是全部用户，按名字排序。
	Users(ctx context.Context) ([]User, error)
	// LoginFailed 记一次密码错误：错误次数加一；加到 maxFailed 时写 LockedUntil = now + lock，错误次数清零。
	// 返回锁到何时（没锁时是零值）。没有这个用户时返回 ErrNotFound。
	LoginFailed(ctx context.Context, name string, now time.Time, maxFailed int, lock time.Duration) (time.Time, error)
	// StartSession 在一个事务里：清掉这个用户的错误次数、删掉他已过期的会话、存下新会话。
	StartSession(ctx context.Context, s Session) error
	// Session 按令牌的 sha256 取会话（不管过没过期）。没有时返回 ErrNotFound。
	Session(ctx context.Context, sum [32]byte) (Session, error)
	// DeleteSession 删一个会话。没有时也不报错。
	DeleteSession(ctx context.Context, sum [32]byte) error
	// ActiveSessions 是每个用户 now 时还没过期的会话数。没有会话的用户不在里面。
	ActiveSessions(ctx context.Context, now time.Time) (map[string]int, error)

	// SaveOAuthLogin 记一次还没完成的网页 OAuth 登录（admin/oauth.go），同时清掉 now 时已经过期的行。
	SaveOAuthLogin(ctx context.Context, l OAuthLogin, now time.Time) error
	// TakeOAuthLogin 在一个写事务里按 state 取出这一行并删掉（一次性）。没有或 now 时已过期返回 nil；这一行的
	// User 不是 user 时不删，返回这一行和 forbidden=true（计划 5.4 第 7 条，照 CPA/sub2api）。
	TakeOAuthLogin(ctx context.Context, state, user string, now time.Time) (l *OAuthLogin, forbidden bool, err error)
	// PeekOAuthLogin 按 state 取这一行但不删（设备码 OAuth 轮询要反复看）。过期的删掉并返回 nil；这一行的
	// User 不是 user 时不删，返回这一行和 forbidden=true。
	PeekOAuthLogin(ctx context.Context, state, user string, now time.Time) (l *OAuthLogin, forbidden bool, err error)
	// DeleteOAuthLogin 删掉一条还没完成的 OAuth 登录/授权状态。没有时也不报错。
	DeleteOAuthLogin(ctx context.Context, state string) error

	// SaveCooldown 记下一个账号（或账号的某个模型）的冷却，盖掉它以前的那条。账号没有、或 c.Gen 对不上时不写，返回 ErrNotFound。
	SaveCooldown(ctx context.Context, c Cooldown) error
	// ClearCooldowns 删掉一个账号的全部冷却（账号级和所有模型级）；没有时也不报错。
	ClearCooldowns(ctx context.Context, account string, gen uint64) error
	// Cooldowns 是 now 时还没到期的冷却（带账号的世代），按账号编号、模型排序。
	Cooldowns(ctx context.Context, now time.Time) ([]Cooldown, error)

	// SaveAccountModels 记下一个账号的模型清单。
	SaveAccountModels(ctx context.Context, m AccountModels) error
	// AccountModels 是全部号的模型清单，按号的名字排序。
	AccountModels(ctx context.Context) ([]AccountModels, error)

	// SaveUsage 记下用量。每个账号每个窗口（Scope、Minutes）只留最新的一行（SeenAt 最晚的）；账号已删或世代不符的行跳过。
	SaveUsage(ctx context.Context, us []Usage) error
	// ReplaceQuota 在一个事务里写一次额度查询的结果：用 q.Usage 替换来源槽位 q.SourceSlot 的用量窗口快照；q.PlanKnown 时
	// 同时写套餐快照（来源 q.PlanSourceSlot，名字空也写，表示上游明确没有套餐名；订阅到期按 q.UntilKnown 三态处理：
	// 为真写 q.SubscriptionUntil 包括清空，为假保留旧值）。账号已删或世代对不上时跳过；用量里的账号必须等于 account 或为空。
	ReplaceQuota(ctx context.Context, q QuotaSnapshot) error
	// Usage 是全部账号每个窗口的最新用量，按账号编号、来源槽位、Scope、窗口长度排序。
	Usage(ctx context.Context) ([]Usage, error)

	// SaveCredits 记下几个账号的重置卡、账户余额（业务包从回复里读到的、查到的）。CardsAt 为零的不改卡，BalanceAt 为零的不改余额；
	// 比已存的旧的不改；账号已删、Gen 对不上的跳过。
	SaveCredits(ctx context.Context, cs []Credits) error
	// Credits 是全部账号存下的重置卡、账户余额，按账号编号排序。没存过的账号不在里面。
	Credits(ctx context.Context) ([]Credits, error)

	// SavePlans 记下几个账号的订阅套餐（业务包从回复里读到的，来源槽位空按 primary）。每个账号只留一行；比已存的旧的不改；
	// 不清已有的订阅到期；账号已删、Gen 对不上的跳过。
	SavePlans(ctx context.Context, ps []Plan) error
	// Plans 是全部账号存下的订阅套餐（带来源槽位和订阅到期），按账号编号排序。没存过的账号不在里面。
	Plans(ctx context.Context) ([]Plan, error)

	// AddRequests 加几行请求记录。Seq 由实现写。
	AddRequests(ctx context.Context, rs []RequestRecord) error
	// Requests 是符合 q 的请求记录，按 At 倒序（At 相同时按 Seq 倒序），最多 q.Limit 行。
	Requests(ctx context.Context, q RequestQuery) ([]RequestRecord, error)
	// CountRequests 把符合 q.RequestFilter 的请求按（时间段、q.By 那一列、结局、状态码）分组计数。只回有请求的组。
	// 例子：{From: 今天 0 点, To: 明天 0 点, Origin: 今天 0 点, Step: 1 小时, By: DimPlatform} 是今天每小时每个平台的计数。
	CountRequests(ctx context.Context, q RequestCountQuery) ([]RequestCount, error)
	// RequestMetrics 把符合 q.RequestFilter 的成功请求按（时间段、q.By 那一列）分组算性能：耗时、首字、输出速度。
	// Groups 只含有成功请求的组；分组和分段的规则同 CountRequests。Total 是整个筛选范围的合计（没有成功请求时 nil）；
	// 按平台/账号分时，Total 和 Groups 一样不算空分组（和 /stats 的 Total 口径一致）。
	RequestMetrics(ctx context.Context, q RequestMetricsQuery) (RequestMetricsResult, error)

	Close() error
}

// 三种可预期的错误。实现返回的错误用 errors.Is 认。
var (
	ErrNotFound = errors.New("不存在")
	ErrExists   = errors.New("已存在")
	ErrConflict = cred.ErrConflict // SaveTokens 时库里已被别人改过
)

// Account 是一个号：一个号一份完整配置（用户 11-26 定）。各字段的意思见 account.Account；这里存的是号自己写的值
// （BaseURL 空表示用上层的，不是生效的地址）。平台和认证方式建号后不能改。
type Account struct {
	Gen       uint64            // 数据库为新账号分配的世代，重建同名账号不复用。
	ID        string            // 号的名字，例如 cx01
	Platform  string            // 平台名，例 openai；必填
	Preset    string            // 产品/接入入口预设（可选），例 bailian_token_plan
	Auth      account.Auth      // 认证方式；加号时空串当作 oauth（以前的号都是 oauth）
	Billing   account.Billing   // 计费方式：subscription / metered
	Note      string            // 备注，只给人看，例“张三的 Max 号”
	Proxy     string            // 这个号所有请求走的代理；空表示不走
	BaseURL   string            // 号自己写的地址；空表示用平台设置的或平台的默认地址
	Format    string            // 几种格式的平台（例 deepseek）的号的格式（claude、responses 或 chat）；别的平台为空
	Options   string            // 号的设置（第 3 层选项，YAML 或 JSON 文本）；空表示不改上层的
	Headers   map[string]string // 这个号自己的请求头；值为空串表示不发
	Identity  map[string]string // 账号层对官方客户端身份的覆盖（见 account.Account.Identity）；nil 表示都用自动的值
	Enabled   bool              // 为假时不挑这个号
	CreatedAt time.Time
	// MaxConcurrency 是这个号同时最多几个请求在上游；0 表示用配置的 limits.account_concurrency（app 的 limiter）。
	MaxConcurrency int
	// DisabledReason 是停用的原因：上游说号被停用（封号）时业务包自动写，例“disable: TOS_VIOLATION”；人工停用写 ReasonManualDisable。
	// 启用时清空。
	DisabledReason string
	// DisableCooling 为真时这个号失败照常换号/重试，但不记冷却（账号层关闭冷却）。
	DisableCooling bool
}

// Paused 报告号是不是人工暂停的：不接请求，但令牌刷新、查额度、查余额、拉模型清单照做（照 sub2api 的 schedulable=false、
// CPA 的 Disabled：auto_refresh_loop.go 照样刷新）。上游停用的号（DisabledReason 是别的）不算，什么都不做（用户 11-29 定）。
func (a Account) Paused() bool { return !a.Enabled && a.DisabledReason == ReasonManualDisable }

// Business 是业务各包用的样子（account.Account）。地址是号自己写的（空表示用上层的），组装根再补成生效的。
func (a Account) Business() account.Account {
	return account.Account{ID: a.ID, Platform: a.Platform, Preset: a.Preset, Auth: a.Auth, Billing: a.Billing,
		Format: a.Format, BaseURL: a.BaseURL, Proxy: a.Proxy, Options: a.Options, Headers: a.Headers,
		Identity: a.Identity, Gen: a.Gen, MaxConcurrency: a.MaxConcurrency, Paused: a.Paused(), DisableCooling: a.DisableCooling}
}

// AccountChange 是 UpdateAccount 要改的项：nil 的不改。平台和认证方式不在这里（建号后不能改）。
type AccountChange struct {
	Note           *string
	Proxy          *string
	BaseURL        *string
	Format         *string
	Preset         *string
	Billing        *account.Billing
	Options        *string
	Headers        *map[string]string // 整个换；空映射表示没有
	DisableCooling *bool
	RenameTo       *string // 改成新名字（和 id 不同时生效）；所有引用跟着改
	MaxConcurrency *int    // 并发上限（0 表示用配置的）；不能是负数
	Enabled        *bool   // 人工启用（true，一起清掉停用原因和冷却）或人工停用（false）
}

// ReasonManualDisable 是人工停用（暂停，见 Account.Paused）时写的原因。
const ReasonManualDisable = "人工停用"

// Store 实现执行器能用的凭据存取（cred.Store）。
var _ cred.Store = Store(nil)

// 凭据的类型在 SDK（rosetta/sdk/cred），执行器也用；这里是别名。
type (
	// ClientIdentity 是 SaveClientIdentity 写的几项：DeviceID 写 Credential.DeviceID，AccountID 写 Credential.AccountID，
	// Email、OrganizationUUID、OrganizationName 写同名的项。空串的不改。
	ClientIdentity = cred.ClientIdentity
	Credential     = cred.Stored
	RefreshResult  = cred.RefreshResult
	UsageWindow    = cred.UsageWindow
	Usage          = cred.Usage
)

// 凭据状态。
const (
	StateOK         = cred.StateOK
	StateRelogin    = cred.StateRelogin
	StateNeedsHuman = cred.StateNeedsHuman
)

// OAuthLogin 是一次还没完成的网页 OAuth 登录（admin/oauth.go）；一次登录在库里存一行，不放内存（plan-web-v2 5.1/5.6）。
type OAuthLogin struct {
	State     string // 32 个随机字节的 base64url；login 请求带过去的 state
	Platform  string
	Slot      string // 凭据槽位；主登录是 primary，附属凭据授权是它自己的槽位
	Account   string
	Relogin   bool
	Verifier  string // PKCE 的 verifier
	User      string // 发起的管理员
	Settings  string // 新号的设置（accountSettingsBody 的 JSON；重新登录时不用）
	Proxy     string // 这次登录换令牌走的代理
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Key 是一个客户端 key，只用来发模型请求（和 /status、/sync）。只存 sha256，不存明文。
type Key struct {
	Name      string
	SHA256    [32]byte
	User      string // 主人，必填；用户停用时他的 key 回 401
	CreatedAt time.Time
}

// UnassignedUser 是以前迁移建的用户：没有主人的旧 key 都归它，管理员再用 rosetta key set --user 分给各人。
const UnassignedUser = "unassigned"

// User 是一个用户：key 的主人。Admin 为真的用户能用用户名加密码登录管理网页。
type User struct {
	Name         string
	Admin        bool
	Enabled      bool   // 为假时他的 key 回 401，他也不能登录
	Note         string // 备注
	PasswordHash string // bcrypt；只有管理员有
	Failed       int    // 连续输错密码的次数
	LockedUntil  time.Time
	PasswordAt   time.Time // 最近改密码的时刻
	CreatedAt    time.Time
}

// UserChange 是 UpdateUser 要改的字段；nil 的不改。
type UserChange struct {
	Admin   *bool
	Enabled *bool
	Note    *string
}

// Session 是一个管理员登录会话。库里只存令牌的 sha256。
type Session struct {
	SHA256    [32]byte
	User      string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Cooldown 是一条冷却。Model 为空是整个账号；非空只冷却这个路由键（模型）。Level 是连续退避的级数（0 表示不是退避）。
type Cooldown struct {
	Account string
	Gen     uint64 // 账号的世代：写入时校验号未被重建，0 表示不指定；读回时总有
	Model   string
	Until   time.Time
	Reason  string // 例如 window_exhausted
	Rule    string // 哪条 error 规则定的
	Level   int
}

// AccountModels 是一个账号的模型清单。
type AccountModels struct {
	Gen       uint64 // 写入时校验号未被重建；0 表示不指定。
	Account   string
	Models    json.RawMessage // 清单的 JSON，由使用方编码；本包不解析
	FetchedAt time.Time       // 上次拉成功的时刻
	Error     string          // 上次拉的错误；成功时为空
}

// Card 是一张重置卡（名字暂定，v3-credits）。例：{ID: "g1", Left: 2, ExpiresAt: 12-03 00:00, Source: "anthropic"}。
type Card struct {
	ID        string    // 上游的卡编号（用卡时要它）
	Left      int       // 还能用几次
	ExpiresAt time.Time // 到期时刻；零值表示不知道
	Source    string    // 来源平台：anthropic、openai
}

// Credits 是一个账号的重置卡（订阅号）和账户余额（有余额接口的 API key 号，v4-billing）。卡按“先用哪张”排（转换器排好的）。
// 订阅号的点数（Codex 的 credits、Antigravity 的 AI 点数）用户 11-27 定不要了，不存。
// 例：{Account: "cc01", Cards: [g1], CardsAt: 10:02}；{Account: "ds01", Balance: 23.5, HasBalance: true, Currency: "CNY", BalanceAt: 10:03}。
type Credits struct {
	Account    string
	SourceSlot string // 来源凭据槽位；空按 primary
	Gen        uint64 // 写入时校验号未被重建；0 表示不指定。读回时不填
	Cards      []Card
	CardsAt    time.Time // 卡是哪个时刻的回复里看到的；零值表示不知道（没查过卡）
	Balance    float64   // API key 号的账户余额
	HasBalance bool      // 查到过账户余额
	Currency   string    // 余额的币种，例 CNY、USD；余额接口不说时为空
	BalanceAt  time.Time // 余额是哪个时刻看到的；零值表示不知道
}

// Plan 是一个账号的订阅快照（名字、订阅到期和来源槽位）：执行器或额度查询认出的结果。
// 例：{Account: "cc01", SourceSlot: "primary", Name: "Max 20x", SubscriptionUntil: 12-15, SeenAt: 10:02}。
type Plan struct {
	Account           string
	Gen               uint64    // 写入时校验号未被重建；0 表示不指定。读回时不填
	SourceSlot        string    // 这个套餐/到期是根据哪份凭据查到的；空按 primary
	Name              string    // 显示名，例 Max 20x、Pro 5x、Ultra
	SubscriptionUntil time.Time // 订阅到期时刻；零值表示不知道
	SeenAt            time.Time // 哪个时刻的回复里看到的
}

// QuotaSnapshot 是一次额度查询要原子写进库的结果。
type QuotaSnapshot struct {
	Account           string
	Gen               uint64
	SourceSlot        string // 用量窗口来自哪份凭据；空按 primary
	Usage             []Usage
	PlanSourceSlot    string // 套餐/到期来自哪份凭据；空按 SourceSlot
	PlanKnown         bool   // 这次查询明确拿到套餐信息（即使名字为空）
	Plan              string
	UntilKnown        bool // 这次查询明确拿到到期信息（即使零值也要清掉旧值）
	SubscriptionUntil time.Time
	SeenAt            time.Time
}

// CredentialBinding 是账号的一份凭据绑定（一个槽位）。
type CredentialBinding struct {
	Slot string
	Kind string // oauth / apikey
	Credential
}

// PrimarySlot 是账号的主推理凭据槽位名。
const PrimarySlot = "primary"

// RequestRecord 是一个请求的记录。不含请求和回复的内容，不含令牌。
type RequestRecord struct {
	Seq       int64     // 实现给的序号：同一个库里唯一，后写的大。AddRequests 不看它
	At        time.Time // 收到请求的时刻
	RequestID string
	Key       string // 客户端 key 名
	User      string // 请求当时 key 的主人（快照：key 后来改归别人也不变）
	Harness   string // 发请求的客户端（客户端目录里的名字，例 claude_code）；认不出、或不是客户端发的（测试连接）是空串
	Model     string
	Platform  string // 最后一次尝试的号的平台（例 deepseek）；没尝试时为空
	Account   string // 最后一次尝试的账号；没尝试时为空
	Attempts  int
	Status    int // 回给客户端的状态码；客户端断开时是 0
	// StreamFailed 是回复已经开始写以后上游出了错（流被截断、流里来了错误）。这时 Status 已经是 200。
	StreamFailed bool
	Millis       int64
	Outcome      Outcome // 读回时实现按 Outcome 的口径算出；AddRequests 不看它
	// Tokens 是上游回复里的用量；nil 表示拿不到（中途断开、上游没回用量、没发出去），不当 0 记。
	Tokens *Tokens
	// Test 是管理员测试连接发的请求（暂定名），不是客户端的。统计照常算它（用户 11-27 定），只在请求记录上标“测试”。
	Test bool
	// Transport 是客户端要的回复方式：http、sse（core.Record.Transport）。UpstreamTransport 是最后一次尝试怎么连的上游：http、sse、ws；没发出去时为空。
	Transport         string
	UpstreamTransport string
	// Fail、Events 只在没正常完成时有：最后一次失败的原因（例 empty_body）、最后一次尝试收到的消息种类（空格隔开，不含内容）。
	Fail   string
	Events string
	// FirstTokenMS 是流式成功请求的首字耗时（收到请求到上游第一个语义内容事件）；nil 表示没记（非流式、失败、旧记录）。
	FirstTokenMS *int64
}

// Tokens 是 token 数，各转换器从上游回复的用量换算成这一套口径（暂定名）。
// 例：Claude 回 input_tokens 8000、cache_read_input_tokens 90000、cache_creation_input_tokens 2000、output_tokens 500
// → {Input 8000, CacheRead 90000, CacheWrite 2000, Output 500}。
type Tokens struct {
	Input      int64 // 未缓存的输入
	CacheRead  int64 // 缓存读取
	CacheWrite int64 // 缓存写入
	Output     int64 // 输出（含推理）
}

// Add 把 o 加进 t。
func (t *Tokens) Add(o Tokens) {
	t.Input += o.Input
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
	t.Output += o.Output
}

// HitRate 是缓存命中率 = 缓存读取 ÷（未缓存输入 + 缓存读取 + 缓存写入），查询时算，不存。分母为 0 时返回 false。
// 例：读 90000、未缓存 8000、写 2000 → 0.9。
func (t Tokens) HitRate() (float64, bool) {
	in := t.Input + t.CacheRead + t.CacheWrite
	if in <= 0 {
		return 0, false
	}
	return float64(t.CacheRead) / float64(in), true
}

// Outcome 是一个请求最后算成哪一种。只由记录里的状态码、尝试次数、StreamFailed 算出，按下面的先后，先中的算：
//
//	client_gone     状态码 0：客户端断开
//	upstream_error  StreamFailed：回复开始后上游出错
//	ok              状态码小于 400
//	quota           状态码 429：号的额度用完、限流，或号都在冷却
//	client_error    别的 4xx：请求不对、太大、上游说请求不对
//	no_account      5xx 且一次都没试：没有号可用
//	upstream_error  别的 5xx：上游出错、连不上
//
// 可用率 = ok ÷ (ok + upstream_error + no_account)；quota、client_error、client_gone 不算进去。
// 口径照 sub2api 的 SLA（ops_repo_dashboard.go:129-131：成功 ÷ (成功 + 非“业务限制”的错误)），
// 不同处：上游回的 429 sub2api 算错误，这里算 quota 不计（订阅号额度用完是预期的，不是上游坏了）。
type Outcome string

// 请求的结局。
const (
	OutcomeOK            Outcome = "ok"
	OutcomeUpstreamError Outcome = "upstream_error"
	OutcomeNoAccount     Outcome = "no_account"
	OutcomeQuota         Outcome = "quota"
	OutcomeClientError   Outcome = "client_error"
	OutcomeClientGone    Outcome = "client_gone"
)

// Outcomes 是全部结局，按上面的顺序。
var Outcomes = []Outcome{OutcomeOK, OutcomeUpstreamError, OutcomeNoAccount, OutcomeQuota, OutcomeClientError, OutcomeClientGone}

// RequestFilter 是筛请求记录的条件。零值的字段不过滤。
type RequestFilter struct {
	From, To time.Time // At 在 [From, To) 里
	Key      string
	User     string
	Platform string
	Account  string
	Model    string
	Status   *int    // 状态码；nil 不过滤，0 是客户端断开
	Outcome  Outcome // 空不过滤
	// Transport 是客户端要的回复方式（http、sse、ws）；空不过滤。
	Transport string
}

// RequestQuery 是查请求记录的条件。
// 例子：{RequestFilter{From: 今天 0 点, Account: "cx01", Status: &429}, Limit: 50} 是 cx01 今天回 429 的最近 50 行。
type RequestQuery struct {
	RequestFilter
	Seq    int64          // 不为 0 时只要这一行
	Before *RequestCursor // 翻页：只要排在它后面的（更早的）
	Limit  int            // 最多几行；不大于 0 时用 50
}

// RequestCursor 是翻页的位置：上一页最后一行的 At 和 Seq。
type RequestCursor struct {
	At  time.Time
	Seq int64
}

// Dim 是分组计数按哪一列分。
type Dim string

// 能按这几列分。空表示不分。
const (
	DimNone     Dim = ""
	DimPlatform Dim = "platform"
	DimModel    Dim = "model"
	DimAccount  Dim = "account"
	DimUser     Dim = "user"
	DimKey      Dim = "key"
)

// RequestCountQuery 是分组计数的条件。
type RequestCountQuery struct {
	RequestFilter
	// Step 大于 0 时按时间分段：At 在 [Origin+i*Step, Origin+(i+1)*Step) 里的算第 i 段。Origin 不能晚于 From。
	// Step 为 0 时都算第 0 段。
	Origin time.Time
	Step   time.Duration
	By     Dim
}

// RequestCount 是一组的计数。
type RequestCount struct {
	Slot    int    // 第几段
	Group   string // By 那一列的值；By 为空时是空串
	Outcome Outcome
	Status  int
	N       int
	Millis  int64     // 这一组的耗时合计
	Last    time.Time // 这一组最晚的 At
	Tokens  Tokens    // 这一组 token 的合计（拿不到用量的请求不算）
}

// RequestMetricsQuery 是性能统计的条件。Step、Origin、By 的含义同 RequestCountQuery；只统计成功请求。
type RequestMetricsQuery struct {
	RequestFilter
	Origin time.Time
	Step   time.Duration
	By     Dim
}

// LatencyStats 是一组成功请求的耗时统计（毫秒）；没有样本时各字段为 nil，Samples 为 0。
type LatencyStats struct {
	AvgMS   *float64
	P50MS   *int64
	P95MS   *int64
	Samples int
}

// RequestMetricsResult 是 RequestMetrics 的结果：按时段、分组的性能，和整个筛选范围的合计。
type RequestMetricsResult struct {
	Groups []RequestMetrics
	Total  *RequestMetrics
}

// RequestMetrics 是一组（时段 + 分组）的性能。成功率、请求数在 RequestCount 里，这里只放成功请求的耗时和速度。
type RequestMetrics struct {
	Slot     int
	Group    string
	Duration LatencyStats // 成功请求的总耗时
	TTFT     LatencyStats // 成功流式请求的首字耗时（first_token_ms 非空）
	// TPSAvg 是首字后的输出速度：1000 × 输出 token 合计 ÷（耗时 - 首字）合计，只算成功、输出至少 2 个 token、
	// first_token_ms 非空且首字后不少于 SpeedMinWindowMS 的请求；没有样本时 nil。
	TPSAvg *float64
}

// SpeedMinWindowMS 是算输出速度所需的最短首字后时间窗（毫秒）：只有几毫秒的请求会算出几千 tok/s 的噪声值，不算。
const SpeedMinWindowMS = 50
