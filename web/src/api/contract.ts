/**
 * 管理网页和 rosetta 服务端之间的接口约定。前端、模拟数据（src/mocks）、后端都照这一个文件。
 *
 * 读法：
 *   - 每个接口一段注释：谁能调、参数、返回、错误码，以及状态——“已实现”是现在的 Go 代码已经有的（提交 40fdf83），
 *     “待后端”是要新做的，“改动”是已有接口要加字段或改行为的。
 *   - 文件末尾的 `endpoints` 把全部接口列成一张表，后端照它逐条实现、逐条打勾。
 *   - 设计出处写在注释里：plan-web-v2.md 的节号（下称 web-v2），plan-order.md 的待定问题号（下称 待定）。
 *
 * 全部接口的共同规矩（已实现的照旧，新接口照这个做）：
 *   1. 接口都在 /api/ 下；本文件和 endpoints 表里写的 /x 都是 /api/x 的简写。
 *      登录靠会话 cookie `rosetta_session`（HttpOnly、SameSite=Strict、Path=/）。
 *      网页本身挂在根地址（照 sub2api）：登录页 /login，各页 /dashboard、/accounts……服务端对没有对应文件的网页地址
 *      一律回 index.html，刷新哪一页都能打开（admin/admin.go 的 page、app/gateway.go 的 site）。模型入口 /v1/… 不变。
 *   2. 谁能调分三种：
 *        公开   —— 不用登录。
 *        登录   —— 任何登录了的用户（管理员或普通用户）。普通用户只看得到、改得到自己名下的东西，服务端负责收窄范围。
 *        管理员 —— 只有 admin 为真的用户；普通用户调回 403。
 *   3. 错误码：400 参数或正文不对；401 没登录、会话过期或被踢；403 不是管理员，或动的不是自己的东西，或跨站写请求；
 *      404 没有这一项；409 已经有了、版本冲突；410 一次性的东西过期了；429 登录锁着。
 *      出错时正文都是 ErrorBody。
 *   4. 时刻一律是带 +08:00 的 RFC 3339 字符串（北京时间），不知道的写 null（类型 Stamp）。
 *   5. 写请求（POST、PUT、PATCH、DELETE）带了 Origin 头时，主机要和请求的主机相同，否则 403。
 *   6. 不返回任何令牌、sha256、密码哈希。key 的明文只在新建时出现一次：库里只存 key 的 sha256，拿不回原文。
 *   7. 数字一律是 JSON number；token 数、字节数都是整数。
 */

// ───────────────────────────── 共用 ─────────────────────────────

/** 带 +08:00 的 RFC 3339 时刻，例如 "2026-11-20T10:29:00+08:00"；不知道是 null。 */
export type Stamp = string | null

/** 出错时的正文。 */
export type ErrorBody = { error: string }

/**
 * 插件编号（11-27 起）：装上时生成，之后不变，例 p_3f9a2c。号、接口参数都写它；网页显示插件的名称（Plugin.name），
 * 只在插件页显示插件，别处按平台显示（PlatformDoc）。插件列表从 GET /api/plugins 来（动态）。
 */
export type PluginName = string

/** 号的凭据类型（用户 11-20 定）：oauth 是登录拿到的令牌（订阅号），apikey 是上游发的 key。 */
export type AuthKind = "oauth" | "apikey"

/** 统计的时间范围：今天（北京时间 0 点起）、最近 7 天、最近 30 天。 */
export type Range = "today" | "7d" | "30d"

/**
 * 一个请求最后算成哪一种（web-v2 10.6）。可用率 = ok ÷ (ok + upstream_error + no_account)；
 * quota、client_error、client_gone 不算进可用率。
 * 后端只按记录里的状态码、尝试次数、流开始后有没有出错算，先中的算（store.Outcome，11-25 mvp-stats）：
 * 状态码 0 → client_gone；流开始后上游出错 → upstream_error；< 400 → ok；429 → quota；别的 4xx → client_error；
 * 5xx 且一次没试 → no_account；别的 5xx → upstream_error。
 */
export type Outcome = "ok" | "upstream_error" | "no_account" | "quota" | "client_error" | "client_gone"

/**
 * token 数和缓存命中率。11-26 step4-tokens 加：各插件从上游回复的用量换算成这 4 个数。
 * 合计时拿不到用量的请求（中途断开等）不算进去。
 * 缓存命中率 = cache_read ÷（input + cache_read + cache_write），查询时算；没有输入时是 null。
 * 例：未缓存 8000、读 90000、写 2000 → hit_rate 0.9。
 */
export type Tokens = {
  /** 未缓存的输入。 */
  input: number
  /** 缓存读取。 */
  cache_read: number
  /** 缓存写入。 */
  cache_write: number
  /** 输出（含推理）。 */
  output: number
  /** 4 个数的和。 */
  total: number
  hit_rate: number | null
}

/**
 * 一段时间里的计数。成功率按 Outcome 的口径算，没有能算的请求时是 null。
 * 11-26 step4-tokens 加回 tokens（req_bytes、resp_bytes 还是没有来源，不加）。
 */
export type Counts = {
  requests: number
  outcomes: Record<Outcome, number>
  success_rate: number | null
  tokens: Tokens
}

/**
 * 一组成功请求的耗时分布（毫秒）。samples 是样本数；没有样本时 avg、p50、p95 都是 null。
 * 分位用线性插值（同 PostgreSQL percentile_cont），四舍五入到整数毫秒。
 */
export type LatencyStats = {
  avg: number | null
  p50: number | null
  p95: number | null
  samples: number
}

/**
 * 一组成功请求的性能（12-27 加）。只算成功、非测试连接、非本地数 token 的请求；失败请求不进这里的耗时/首字/速度。
 * ttft_ms 只算流式请求里记了 first_token_ms 的（非流式、旧记录不进）；duration_ms 算所有成功请求。
 * avg_tps = 首字后输出速度：1000 × 输出 token 合计 ÷（耗时 - 首字）合计，只算成功、输出至少 2 个 token、有首字且首字后至少 50ms 的请求；没有样本时 null。
 * 注意：第 25 版迁移以前的旧请求 transport 为空，不算进这里的耗时/首字/速度（只算进 Counts）。
 */
export type Performance = {
  ttft_ms: LatencyStats
  duration_ms: LatencyStats
  avg_tps: number | null
}

// ───────────────────────────── 登录和身份 ─────────────────────────────

/**
 * GET /api/setup —— 公开。已实现。
 * 返回库里有没有启用的管理员；登录页没有管理员时显示建管理员的命令。
 */
export type Setup = { has_admin: boolean }

/**
 * POST /api/login —— 公开。已实现；改动（待后端）：普通用户也能登录。
 * 正文 LoginRequest。成功 204，Set-Cookie 带会话（7 天，不续期）。
 * 错误：400 正文不对；401 “用户名或密码不对”（名字不存在、没设密码、已停用、密码错都回这一句）；
 *       429 连续错 5 次锁 15 分钟，正文写锁到何时。
 * 改动：现在只有 admin 为真的用户能登录。用户新定：普通用户设了密码也能登录，只看自己的 key 和用量（web-v2 外，本文定）。
 */
export type LoginRequest = { name: string; password: string }

/** POST /api/logout —— 公开。已实现。删掉这个会话，回 204 和过期的 cookie；没登录也回 204。 */

/**
 * GET /api/whoami —— 登录。已实现（admin/session.go）。
 * 网页按 admin 决定导航和页面：管理员看全部；普通用户只有“我的 key”“我的用量”。
 * 现在只有管理员能登录，所以 admin 总是 true。
 */
export type Me = {
  name: string
  admin: boolean
}

/**
 * PUT /api/me/password —— 登录。已实现（mvp-accounts）。
 * 自己改自己的密码，要输旧密码。改完踢掉自己的全部会话（含这一个，照 sub2api 改密码让全部令牌失效），回 204 和过期的 cookie，网页回登录页。
 * 错误：400 新密码不合格（空的，或超过 72 个字节）；403 旧密码不对（和登录一样记一次失败）；429 连续错 5 次锁 15 分钟。
 * 管理员改别人的密码用 PUT /users/{name}/password（已实现，不要旧密码）。
 */
export type ChangeMyPassword = { old_password: string; password: string }

// ───────────────────────────── 总览和仪表盘 ─────────────────────────────

/** 一段的请求数和失败数（已实现的 /overview 用）。 */
export type Bucket = { from: Stamp; total: number; failed: number }

/**
 * GET /api/overview —— 管理员。已实现。
 * 号数、启用数、冷却中的号数；今天的请求数和失败数；最近 24 小时按小时（24 段）。
 * 仪表盘做好以后网页改用 /dashboard；这个接口留着，不改。
 */
export type Overview = {
  accounts: number
  enabled: number
  cooling: number
  today: Bucket
  hourly: Bucket[]
}

/**
 * GET /api/dashboard?range=today|7d|30d —— 管理员。已实现（11-25 mvp-stats；从请求记录现算，不另存 request_hours）。
 * 仪表盘顶上的卡片和趋势。分布、排行用 /stats；可用性用 /availability。
 * today 是今天 0 点到明天 0 点；7d、30d 是到今天为止的 7、30 天（北京时间）。
 * 错误：400 range 不对；403 不是管理员。
 */
export type Dashboard = {
  range: Range
  from: Stamp
  to: Stamp
  accounts: {
    total: number
    enabled: number
    /** 有问题：凭据不是 ok，或在冷却，或最近 1 小时失败过半。 */
    problem: number
  }
  /** 选中的时间范围里的合计。 */
  counts: Counts
  /** 上一段同样长的时间的合计，用来算“比上一段多了还是少了”。 */
  previous: Counts
  models: {
    /** 各号模型清单合起来有几个模型。 */
    listed: number
    /** 这段时间实际用到几个。 */
    used: number
  }
  /** 选中的时间范围里成功请求的性能（12-27 加）。 */
  performance: Performance
  /** 流量：最近 1 小时平均每分钟。tokens_per_min 是输入、输出、缓存读写合计 ÷ 60（同 Counts.tokens.total）。 */
  traffic: {
    requests_per_min: number
    tokens_per_min: number
  }
  /** 趋势：today 按小时 24 段，7d、30d 按天（北京时间）。每段带结果、token 分开计数和性能。 */
  series: Array<{ from: Stamp; counts: Counts; performance: Performance }>
}

/** /stats 的 by 参数：按什么分开。 */
export type StatsBy = "platform" | "model" | "account" | "user" | "key" | "hour" | "day"

/**
 * GET /api/stats —— 登录。已实现（11-25 mvp-stats）。
 * 参数：from、to（RFC 3339，对齐到整点；或者写 range=today|7d|30d 代替）；by（StatsBy）；
 *       过滤：platform、model、account、user、key（精确值，可以同时写几个）；
 *       limit（默认 100，最多 1000；按 hour、day 分时不截）；metrics=1（每行和 total 带 performance，12-27 加）。按小时分最多 31 天，按天分最多 400 天。
 * 普通用户：服务端强制 user=自己，account、platform 过滤不管；by=user、account、platform 回 403（只能按 key、model、hour、day 看自己的）。
 * 返回：每一组一行，按请求数倒序（hour、day 按时间先后，每段一行，key 是那一段开始的时刻，没请求的段也在）；
 *       others 是 limit 以外的合计（没有就是 null）。
 * 错误：400 参数不对；403 普通用户越权。
 */
export type Stats = {
  by: StatsBy
  from: Stamp
  to: Stamp
  /** metrics=1 时每一行带 performance（没有成功请求的行不写）；others 不带性能。 */
  rows: Array<{ key: string; counts: Counts; last_used_at: Stamp; performance?: Performance }>
  others: Counts | null
  total: Counts
  /** metrics=1 时整段的性能（成功请求；不含测试连接和本地数 token）。 */
  performance?: Performance
}

/** 状态条一根竖条的颜色（web-v2 10.5）：≥99% 绿，95% 到 99% 黄，< 95% 红，没数据灰。 */
export type AvailabilityLevel = "ok" | "degraded" | "down" | "none"

/** 状态条的一根：一天或一小时。 */
export type AvailabilitySlot = {
  from: Stamp
  /** 能算进可用率的请求数。少于 10 次时网页把颜色变浅，悬停写“样本少”。 */
  counted: number
  ok: number
  rate: number | null
  level: AvailabilityLevel
  quota: number
  client_gone: number
  /**
   * 主要错误：前 3 个和次数（只数 upstream_error、no_account）。code 是回给客户端的状态码，例如 "502"、"503"；
   * 流开始后上游出错写 "stream_failed"（11-25 mvp-stats：记录里没存上游的错误类型，用状态码代替）。
   */
  top_errors: Array<{ code: string; count: number }>
}

/**
 * GET /api/availability?span=90d|24h&platform=…&by=account —— 管理员。已实现（11-25 mvp-stats；11-27 按平台分；11-29 by=account 按号分）。
 * span=90d：每平台 90 根（每天一根，北京时间，最右边是今天）；span=24h：每根一小时，最右边是现在这个小时。
 * 平台是程序里加载了的插件的平台里、有账号或这段时间有请求的，按插件的先后排。带 platform 时只回这个平台，models 里是它这段时间用过的每个模型一行
 * （按客户端要的模型名，点开一行时网页再要）。只用真实请求算，不发探测。
 * 口径照 sub2api 的 SLA（ops_repo_dashboard.go:129-131：成功 ÷ (成功 + 非业务限制的错误)）、按小时汇总（ops_repo_preagg.go:22-33）；
 * 不同处：上游回的 429 sub2api 算错误，这里算 quota 不计。
 * 错误：400 span 不对；403 不是管理员；404 没有这个平台。
 */
export type Availability = {
  span: "90d" | "24h"
  rows: Array<{
    platform: string
    /** 整段的可用率。 */
    rate: number | null
    slots: AvailabilitySlot[]
    models?: Array<{ model: string; rate: number | null; slots: AvailabilitySlot[] }>
  }>
  /** 只在 by=account 时有（rows 是空的）：每个号一行，账号卡片的状态条用（11-29，照 CPA 账号卡片的“请求”）。ok、failed 是整段的成功、失败数。 */
  accounts?: Array<{ account: string; rate: number | null; ok: number; failed: number; slots: AvailabilitySlot[] }>
}

// ───────────────────────────── 账号 ─────────────────────────────

/**
 * 一个额度窗口的最新用量。已实现（11-26 v2-quota 加 scope、seen_at）。上限都是 100%。
 * scope 是这个窗口管哪些模型：空是整个号（Claude、Codex）；Google 号是一组模型（例 "Gemini Models"）或一个模型名。
 * window_minutes 为 0 表示上游没说窗口长度（Google 拉清单时顺路读到的每个模型的额度）。seen_at 是从哪个时刻的回复里看到的。
 */
export type UsageWindow = { scope: string; window_minutes: number; used_percent: number; reset_at: Stamp; seen_at: Stamp }

/** GET /api/accounts 的一项：号的完整配置（号自己写的值）和状态。已实现（11-26 改）。不含令牌。 */
export type Account = {
  /** 号的名字。 */
  id: string
  /** 用哪个插件（插件编号）；迁移前的号为空串（legacy 是原来的上游名）。网页不显示插件，显示平台。 */
  plugin: PluginName
  legacy: string
  note: string
  /** 代理；空表示不走代理。 */
  proxy: string
  /** 号自己写的地址；空表示用插件设置的或插件的默认地址。 */
  base_url: string
  /** 兼容接口号的格式（claude、responses）；别的插件为空。 */
  format: string
  /** 号的平台（例 deepseek、openai），总有（11-27 起只有一个平台的插件也写上）。卡片、列表、筛选都按它。 */
  platform: string
  /** 号的设置（第 3 层，YAML 或 JSON 文本）。 */
  options: string
  headers: Record<string, string>
  /** 凭据类型。卡片上的小标签写“OAuth”或“API key”，筛选能按它筛。 */
  auth: AuthKind
  /** 为假时不挑这个号。 */
  enabled: boolean
  /** 人工暂停的号（enabled 为假）：不接请求，令牌刷新、查额度、同步模型照做。 */
  paused: boolean
  /** 上游停用这个号的原因（例如 "disable: TOS_VIOLATION"）；启用着、暂停着时为空。 */
  disabled_reason: string
  created_at: Stamp
  /** ok、relogin（要重新登录）、needs_human（要人工处理）；读不了凭据时为空。 */
  credential_state: string
  /** 登录的邮箱（凭据里的）；api key 号、不知道时为空。 */
  email: string
  /** api key 号的密钥提示：前 3 位 + “…” + 末 4 位（例 sk-…a1b2）；别的号、密钥太短时为空。 */
  key_hint: string
  /** 访问令牌的过期时刻。api key 号没有过期，为 null。 */
  expires_at: Stamp
  /** 订阅到期时刻（ChatGPT 号读 id_token，导入 sub2api 账号时带过来）；不知道时 null。v4-cards 加。 */
  subscription_until: Stamp
  /** 订阅套餐的显示名（插件认出的，例 Max 20x、Pro 5x、Ultra；查询额度时更新）；没认出过是空串。v4-plans 加。 */
  plan: string
  /** 套餐是哪个时刻查到的；没认出过是 null。 */
  plan_at: Stamp
  /** 上次刷新令牌的时刻（请求里、后台、手动的都算）；没刷过是 null。11-26 v2-refresh 加。 */
  refreshed_at: Stamp
  /** 上次刷新失败的原因（例“授权已撤销”“连不上刷新地址”）；成功是空串。 */
  refresh_error: string
  /** 下次刷新的时刻；不会自动刷新（api key 号、停用、要重新登录、不知道过期时刻）时是 null。 */
  next_refresh_at: Stamp
  /** 没在冷却时为 null。reason 例如 window_exhausted；rule 是哪条错误规则定的。 */
  cooldown: { until: Stamp; reason: string; rule: string; model?: string } | null
  usage: UsageWindow[]
  /** 重置卡（v3-credits 加）；API key 号查到的账户余额也在这（currency 是币种，v4-billing）。 */
  credits: AccountCredits
  /** 余额查询（v4-billing）：有余额接口的 API key 号才有；余额低于 warn_below 标黄、低于 low_below 标红（0 不标）。没有时 null。 */
  balance_query: BalanceQuery | null
  /** 模型清单里几个模型；没同步过是 0。 */
  models: number
  /** 同时最多几个请求：号自己设了用号的，否则是配置的 limits.max_concurrency；0 不限。 */
  max_concurrency: number
  /** 这个号失败后不记冷却（账号层开关）。 */
  disable_cooling: boolean
  /** 上次拉成模型清单的时刻；没拉到过是 null。11-26 step4-accounts-ui 加。 */
  models_fetched_at: Stamp
  /** 上次拉清单的错误（清单还是上次拉成功的）；没错是空串。 */
  models_error: string
  /** 号的设置（options）解成 JSON；没写或写坏了是 null。网页表单用它，不用自己解 YAML。 */
  settings: Record<string, unknown> | null
  /** 这个号自己写了、盖过上一层的项：号的设置里的每个选项名，加 base_url、headers、max_concurrency（写了时）。例 ["model_map","proxy"]。 */
  overrides: string[]
}

// ───────────────────────────── 模型路由（routing） ─────────────────────────────

/** 路由目标类型：平台（platform，该平台下全部账号）或单个账号（account）。 */
export type RoutingTargetType = "platform" | "account"

export type RoutingTarget = { tier: number; seq: number; type: RoutingTargetType; target_id: string; weight: number }

/** 一条模型路由规则：pattern 是模型名精确值或通配，targets 按 tier、seq 排好，tier 小的层先用。 */
export type RoutingRule = {
  id: number
  pattern: string
  enabled: boolean
  strategy: string
  fallback_rest: boolean
  sort_order: number
  note: string
  updated_at: Stamp
  targets: RoutingTarget[]
}

export type RoutingRules = { rules: RoutingRule[] }

/** POST/PUT 的路由规则正文；targets 不含 seq（服务端按同层先后编）。 */
export type RoutingRuleInput = {
  pattern: string
  enabled: boolean
  strategy: string
  fallback_rest: boolean
  sort_order: number
  note: string
  targets: Array<{ tier: number; type: RoutingTargetType; target_id: string; weight: number }>
}

export type RoutingSimulation = {
  model: string
  rule_id?: number
  rule_pattern?: string
  fallback_rest?: boolean
  candidates: Array<{ account: string; platform: string; tier: number; available: boolean; reason?: string }>
  warnings: string[]
}

/** GET /api/accounts —— 管理员。已实现。插件列表另见 GET /api/plugins。 */
export type Accounts = { accounts: Account[] }

/** 加号、改号都能写的号的设置（PATCH 时没写的不改）。 */
export type AccountSettings = {
  note?: string
  proxy?: string
  base_url?: string
  format?: string
  /** 平台：几个平台的插件要写；只有一个平台的插件可不写。 */
  platform?: string
  options?: string
  headers?: Record<string, string>
  /** 这个号同时最多几个请求；0 用配置的 limits.max_concurrency。 */
  max_concurrency?: number
  /** 这个号失败后不记冷却（账号层开关）。 */
  disable_cooling?: boolean
}

/**
 * POST /api/accounts —— 管理员。已实现。成功 201 和 {"id"}。
 * credentials 是凭据 JSON 的原文（字符串），格式同 rosetta account add --credentials 的文件，写错时能说出第几行：
 *   - OAuth 号：{"access_token", "refresh_token", …}；
 *   - API key 号：{"api_key": "sk-…"}（上游发的 key，不是 rosetta 自己的 key）。凭据类型由服务端从内容认出。
 * 错误：400 写法、插件、设置、凭据不对，或这个插件不收这种凭据；409 名字已有。
 */
export type ImportAccount = { id: string; plugin: string; credentials: string } & AccountSettings

/**
 * PATCH /api/accounts/{id} —— 管理员。已实现（和 rosetta account set 同一组函数）。只改写了的字段。
 * enabled=true 是手动启用：一起撤掉冷却、清掉停用原因；enabled=false 是人工停用。max_concurrency 写 0 表示用配置的。
 * 号的设置先和加号同一套检查，不过就一项都不改。插件、认证方式不能改（写了回 400）。
 * 成功 204。错误：400 并发是负数、设置不对；404 没有这个号。
 */
export type AccountUpdate = { enabled?: boolean } & AccountSettings

/**
 * POST /api/accounts/check —— 管理员。11-26 step4-accounts-ui 加。当场查，不写库：
 *   - 写了 plugin：查要新加的号（名字写法、名字已有、地址、格式、代理写法、请求头、号的设置），和加号同一套检查；
 *   - 没写 plugin：查对已有的号 id 的改动，和 PATCH 同一套检查。号没有回 404。
 * 总回 200，问题按项放在 problems 里（field 同字段名：id、plugin、base_url、format、proxy、headers、options、max_concurrency）。
 * 例：{"id":"ds01","plugin":"p_3f9a2c","auth":"apikey","format":"claude","base_url":"https://api.deepseek.com/anthropic"}
 */
export type AccountCheck = { id: string; plugin?: string; auth?: AuthKind } & AccountSettings
export type Problem = { field: string; message: string }
export type CheckResult = { ok: boolean; problems: Problem[] }

/**
 * POST /api/accounts/import/preview、POST /api/accounts/import —— 管理员。11-26 v2-import 改（暂定）：先预览后导入。
 * 认三种格式：rosetta 自己的凭据（插件用 plugin）、CPA 的认证文件（按 type 认插件）、sub2api 的账号导出（按平台和类型认）。
 * sources 是上传的文件（JSON 或 zip，按内容认）或贴的一段 JSON，data 是 base64。预览不写库；导入用同样的正文，再认一遍再写库，
 * 所以预览看到什么就写什么。names 是预览表里改的名字（键是行的 key），skip 是去掉的行。正文最大 16 MB。错误：400 没有内容。
 * 每行：action 是 add（新号）、update（认出是已有的号，只换令牌）、skip、fail（reason 说原因）；carried 是带过来的设置
 * （from 原字段名，to 号的哪一项：note、proxy、max_concurrency、headers、options）；dropped 是没带过来的字段和原因。
 */
export type ImportBody = { plugin?: string; sources: Array<{ name: string; data: string }>; names?: Record<string, string>; skip?: string[] }
export type ImportAction = "add" | "update" | "skip" | "fail"
export type ImportRow = {
  key: string
  format: "rosetta" | "cpa" | "sub2api" | ""
  plugin: string
  /** 认出的平台（例 sub2api 的 deepseek 号记 deepseek，认不出记 other）；插件只有一个平台时为空串。 */
  platform: string
  auth: string
  name: string
  email: string
  action: ImportAction
  account: string
  reason?: string
  carried: Array<{ from: string; to: string }>
  dropped: Array<{ field: string; reason: string }>
  renamed: boolean
}
export type ImportRows = { rows: ImportRow[] }

/**
 * GET /api/suggested-map?plugin=…&account=… —— 管理员。11-26 step4-accounts-ui 加（暂定）。推荐的模型映射（客户端发的名字 → 发给号的名字），
 * 加号时预填，用户可改可删：写了 account 且这个号拉到了清单时按清单算（source=models，例清单有 claude-opus-5-5-high 就给
 * claude-opus-5-5 → claude-opus-5-5-high）；否则用插件给的起点表（source=default）；插件没有起点表时 source=none、map 为空。
 * 错误：400 没写 plugin；404 没有这个插件或号。
 */
export type SuggestedMap = { plugin: string; account: string; source: "models" | "default" | "none"; models: number; map: Record<string, string> }

/** DELETE /api/accounts/{id} —— 管理员。已实现。连同凭据、冷却、模型清单、用量一起删。成功 204；404 没有。 */

/**
 * POST /api/accounts/batch —— 管理员。已实现（mvp-accounts，照 sub2api 的 BatchDelete）。
 * action：enable（同 PATCH enabled=true，撤冷却）、disable（人工停用）、delete。一个号一个号地做，每个号的结果分开回；
 * 一个号失败（例如不存在）不影响别的号。重复的编号只做一次。回 200。错误：400 action 不对或 ids 为空。
 * 同步模型清单用 POST /sync（按插件同步）。
 */
export type AccountBatch =
  | { ids: string[]; action: "enable" | "disable" | "delete" }
  | { ids: string[]; action: "proxy"; proxy: string }
  /** 11-26 v2-refresh 加：马上刷新令牌；失败的号 error 是原因（例“授权已撤销”）。 */
  | { ids: string[]; action: "refresh" }
export type AccountBatchResult = { results: Array<{ id: string; ok: boolean; error?: string }> }

/**
 * POST /api/accounts/{id}/refresh —— 管理员。11-26 v2-refresh 加（照 sub2api 的 POST /accounts/:id/refresh）。
 * 马上刷新令牌，等刷完再回。刷新失败也回 200，ok 为假、error 是原因（例“授权已撤销”）。
 * 错误：404 没有这个号；400 不能刷新（停用了、不是登录的号）。
 */
export type RefreshResult = { ok: boolean; error?: string }

/**
 * GET /api/accounts/{id}/models —— 管理员。已实现（mvp-accounts）。
 * 这个号上次拉到的模型清单（只读已存的，不去上游拉；要拉用 POST /sync）。
 * 上游不同步清单、或还没拉过时 fetched_at 为 null、models 为空。错误：404 没有这个号。
 * POST /api/accounts/{id}/sync —— 管理员。11-26 step4-accounts-ui 加。马上给这一个号拉一次清单，回同样的正文；
 * 号不在用（没有、停用着）回 404。
 */
export type AccountModels = { account: string; fetched_at: Stamp; error: string; models: ModelEntry[] }

/**
 * 号的重置卡（v3-credits，11-27）和 API key 号的账户余额（v4-billing）。查询额度时一起查：Claude 订阅号、ChatGPT 登录号有重置卡。
 * cards 是还能用几次（没到期的卡合计），0 是没有卡或没查过；cards_expire_at 是这些卡里最早的到期时刻。
 * balance 是 API key 号的账户余额（currency 是币种）；没有余额接口或没查过时是 null。订阅号的点数 11-27 去掉了。
 * 卡的编号不给网页（用卡时后端挑第一张）。
 */
export type AccountCredits = { cards: number; cards_expire_at: Stamp; cards_at: Stamp; balance: number | null; balance_at: Stamp; currency: string }

export type BalanceQuery = { warn_below: number; low_below: number }

/** 用卡的 6 种结果（照 Claude Code 的 reset_rate_limits；Codex 的结果对过来）。 */
export type CardUseResult = "reset" | "already_used" | "not_limited" | "cooldown" | "ineligible" | "unavailable"

/**
 * POST /api/accounts/{id}/use-card —— 管理员。v3-credits 加。用一张重置卡，只发一次、失败不自动重试。
 * result 是上游说的结果；没拿到时是空串，error 是原因。unknown 为真：请求可能到了上游、不知道扣没扣卡（10 分钟内再用这张卡沿用
 * 同一个编号，不会多扣）。错误：400 没有能用的卡（没查过、用完了）或这个号没有重置卡；404 服务没开。
 */
export type CardResult = { result: CardUseResult | ""; error?: string; unknown: boolean }

/** 查额度拿到的一个用量窗口。scope 同 UsageWindow。 */
export type ProbeWindow = { scope: string; minutes: number; used_percent: number; reset_at: Stamp }

/**
 * POST /api/accounts/{id}/probe —— 管理员。已实现（11-26 v2-quota 扩到三家）。在这个号上发官方客户端自己查额度的请求：
 * Claude 订阅号发 GET /api/oauth/usage（v3-credits 起，窗口和重置卡一起）；ChatGPT 登录号先查重置卡再发 GET wham/usage；
 * Google 登录号先发 loadCodeAssist（认套餐）再发 retrieveUserQuotaSummary。查卡失败时 cards_error 是原因。
 * 回上游的状态码和用量窗口（也记进号的 usage）；上游回错时 error 是原因。错误：400 这个号不能查额度（API key 号、兼容接口）；
 * 404 服务没开。
 */
export type ProbeResult = { status: number; usage: ProbeWindow[]; error?: string; last_probe_at: Stamp; cards_error?: string
  /** API key 号查到的账户余额和币种（v4-billing）；别的号不写。 */
  balance?: number; currency?: string }

/**
 * POST /api/accounts/{id}/test —— 管理员。11-26 v2-test 加（测试连接，暂定名）。在这个号上发一条最小的请求（"Hi"，
 * max_tokens 5），走和真实请求同一个插件、令牌、代理，不走路由挑号。body 可以空；model 空时用号清单里第一个能用的。
 * 上游不通也回 200：ok 为假，带状态码、错误原文、这个错误怎么处理这个号（例“这个号冷却到 11-26 14:20（约 30 分钟）”）。
 * 这条请求记进请求记录（RequestRow.test 为真），统计照常算。错误：400 不能测（停用了、没有清单又没写模型）；404 没有这个号。
 */
export type TestRequest = { model?: string }
export type TestResult = {
  ok: boolean
  model: string
  status: number
  /** 第一个字到的耗时；没收到内容时 null。 */
  first_ms: number | null
  total_ms: number
  /** 回复的前 200 个字。 */
  reply: string
  tokens: Tokens | null
  error: string
  /** 不通时：这个错误怎么处理这个号。 */
  action: string
  request_id: string
}

/**
 * POST /api/oauth/start —— 管理员。已实现（admin/oauth.go）。
 * 加新号写 plugin 和 account（还能写号的设置）；重新登录已有的号只写 account。能登录的插件：auths 里有 oauth 的
 * （网页按 Plugin.auths 筛）。proxy 是换令牌走的代理（新号也存成号的代理）。
 * 返回授权地址和 state，10 分钟过期。错误：400 名字写法、插件不支持登录、代理写错、api key 号；404 重新登录的号没有；409 名字已有（加新号时）。
 */
export type OAuthStart = { plugin?: string; account: string } & AccountSettings
export type OAuthStarted = { url: string; state: string; expires_at: Stamp }

/**
 * POST /api/oauth/finish —— 管理员。已实现（admin/oauth.go）。
 * callback 是浏览器地址栏里整段回调地址（也认只有查询串 code=…&state=…，和 Claude 回调页给的 code#state）。
 * 新号 201；更新已有的号 200：重新登录，或新登录的其实是已有的号（同一个插件、邮箱相同、账号编号和组织不冲突；照 CPA
 * 同一个身份更新凭据），这时 account 是那个已有的号的编号。email、plan 不知道时为空串。
 * 错误：400 地址不对、带 error（正文是 error_description 原文）、code 不对；403 不是发起的管理员；
 *       409 重新登录登进去的是别的号（邮箱、账号编号或组织不一样）；410 没有这次登录（过期、已完成、state 不对）；
 *       502 换令牌的请求没拿到上游的回复。
 */
export type OAuthFinish = { callback: string }
export type OAuthFinished = { account: string; email: string; plan: string }

// ───────────────────────────── 请求记录 ─────────────────────────────

/**
 * GET /api/requests 的一行。已实现（11-25 mvp-stats 加 seq、user、upstream、outcome）。不含对话内容和令牌。
 * 普通用户看自己的请求时，服务端把 account、platform 置空（不暴露号池）。
 * 11-25 去掉了 upstream_model、stream、first_token_ms、error_code、error_message、req_bytes、resp_bytes：
 * 后端现在不采集这些，要时再加（转换器交出计量、请求记录加列）。11-26 加回 tokens；12-27 加回 first_token_ms 和 tps。
 */
export type RequestRow = {
  /** 序号，详情接口用它。 */
  seq: number
  at: Stamp
  request_id: string
  key: string
  /** 客户端请求的模型名。 */
  model: string
  account: string
  /** 一共试了几次（换号重试也算）。 */
  attempts: number
  /** 回给客户端的状态码；0 是客户端断开。 */
  status: number
  /** 总耗时：收到请求到回完最后一个字节。 */
  duration_ms: number
  /** 12-27 加：流式成功请求的首字耗时（收到请求到上游第一个语义内容块，含思考/工具调用），毫秒；非流式、失败、旧记录是 null。 */
  first_token_ms: number | null
  /** 12-27 加：首字后输出速度（output_tokens × 1000 ÷（duration_ms - first_token_ms））；输出不足 2 个、没有首字或首字后不足 50ms 时 null。 */
  tps: number | null
  /** 请求当时 key 的主人（快照）。 */
  user: string
  /** 最后一次尝试的号的平台（例 deepseek）；没尝试时为空（11-27 起，以前的记录启动时按号补上）。 */
  platform: string
  outcome: Outcome
  /** 11-26 step4-tokens 加：这个请求的 token 数和命中率；拿不到用量（中途断开、上游没回用量）时 null。 */
  tokens: Tokens | null
  /** 11-26 v2-test 加：管理员测试连接发的（不是客户端的）。 */
  test: boolean
  /** 11-29 加：客户端要的回复方式（照 sub2api 的 request_type）：http 一次回完、sse 流式。 */
  transport: Transport | ""
  /** 11-30 加：发请求的客户端（客户端目录里的名字，例 claude_code，按 User-Agent 认）；认不出、测试连接是空串。 */
  harness: string
  /** 11-29 加：最后一次尝试怎么连的上游：http、sse、ws；没发出去时为空。 */
  upstream_transport: Transport | ""
  /** 11-29 加，只给管理员，只在没正常完成时有：失败的原因（例 empty_body）、最后一次尝试收到的消息种类（空格隔开，不含内容）。 */
  fail: string
  events: string
}

export type Transport = "http" | "sse" | "ws"

/** 当前筛选条件下的合计（不受翻页影响），页面顶上的数字格用。 */
export type RequestSummary = {
  requests: number
  success_rate: number | null
  /** 平均总耗时（含失败请求）；没有请求时为 null。 */
  avg_duration_ms: number | null
  /** 12-27 加：成功请求的首字、耗时、速度（口径同 Performance，不含测试连接和本地数 token）。 */
  performance: Performance
  /** 11-26 step4-tokens 加：token 合计和命中率。 */
  tokens: Tokens
}

/**
 * GET /api/requests —— 登录。已实现（11-25 mvp-stats 加 user、upstream、outcome 参数和 summary；普通用户只回自己的）。
 * 参数：from、to（RFC 3339，左闭右开）、key、user、platform、account、model、status、outcome、transport（http、sse、ws）、
 *       limit（默认 50，最多 200）、cursor（上一页的 next_cursor）、summary（默认 1；写 0 时服务端不统计合计和性能，返回零值，
 *       翻页加载更多时用，避免每页都全量重扫）。按时间倒序。
 * next_cursor 为 null 表示没有下一页。summary 是整个筛选结果的合计。
 * 普通用户：服务端强制 user=自己，写 account、platform 参数时忽略。错误：400 参数不对。
 * 11-25 去掉了 stream、q、sort、order：后端没有对应的列，或翻页只按时间。
 */
export type RequestPage = { requests: RequestRow[]; next_cursor: string | null; summary: RequestSummary }

export type RequestFilter = {
  from?: string
  to?: string
  key?: string
  user?: string
  platform?: string
  account?: string
  model?: string
  status?: string
  outcome?: Outcome | ""
  transport?: Transport | ""
}

/**
 * GET /api/requests/{seq} —— 登录（普通用户只能看自己的）。已实现（11-25 mvp-stats）。
 * 就是记录里的一行（同 RequestRow）：记录里没存的东西（上游错误正文、每次尝试）不回，对话内容和令牌也不存不回。
 * 错误：400 序号不是正整数；403 普通用户看别人的；404 没有这一行。
 */
export type RequestDetail = RequestRow

// ───────────────────────────── 插件和模型 ─────────────────────────────

/** 一个模型。已实现。 */
export type ModelEntry = { slug: string; visibility: string; priority: number; min_version: string }

/**
 * 平台目录里的一个平台：网页显示的名称、图标、颜色。11-26 v3-platforms 加（暂定名）；v5-deepseek 起平台目录是框架预置的，
 * 平台不带默认地址（默认地址归插件，见 Plugin.base_urls）。
 * icon、icon_dark 是 SVG 原文（空时显示显示名的第一个字；icon_dark 空时深色主题也用 icon）；color 是 #rrggbb。
 * 例：{"name":"deepseek","title":"DeepSeek","icon":"<svg…>","icon_dark":"","color":"#4d6bfe"}。
 */
export type PlatformDoc = { name: string; title: string; icon: string; icon_dark: string; color: string }

/** GET /api/plugins 的一项：插件的元数据、插件设置（第 2 层）、用它的（启用的）号和每个号的模型清单。已实现（11-26）。 */
export type Plugin = {
  /** 插件编号（11-27 起），例 p_3f9a2c。网页上叫 Plugin ID。 */
  id: PluginName
  /** 名称（能在插件详情页改；默认是插件声明的显示名，例 OpenAI）。 */
  name: string
  /** 描述：用户自己写的一句话，默认空（11-27 用户定：空就不显示）。 */
  note: string
  /** 勾上的认证方式：oauth（网页登录、导入凭据）、apikey（填 key）。添加账号只按它列插件（v5-detail）。 */
  auths: AuthKind[]
  /** 插件实现了的认证方式；auths 只能从这里选（编辑插件对话框）。 */
  supported_auths: AuthKind[]
  /** 号上要选的格式（例 DeepSeek：chat、claude、responses）；只有一种格式的插件为空数组。 */
  formats: string[]
  /** 默认地址：格式 → 地址（v5-deepseek；只有一种格式的插件键是那一种格式），例 DeepSeek {"claude":"https://api.deepseek.com/anthropic","chat":"https://api.deepseek.com"}。 */
  base_urls: Record<string, string>
  converters: string[]
  /** 适用平台（至少一个）：从平台目录里选，能在插件详情页改（11-27）；一个平台可以有几个插件。 */
  platforms: PlatformDoc[]
  /** 插件设置（rosetta.yaml 的 plugin_settings）。options 是插件的选项原样转成 JSON，没写是 null。 */
  settings: { base_url: string; count_tokens: string; disable_cooling: boolean; options: unknown }
  /** 各号清单的并集有几个模型。 */
  models: number
  accounts: Array<{ account: string; fetched_at: Stamp; error: string; models: ModelEntry[] }>
  /** 新模型：各号已同步的清单里有、插件的模型目录里没有的（v5-detail）；没有模型目录的插件是 null。 */
  new_models: string[] | null
}

/**
 * 插件目录里一个插件的状态（admin/pluginmgr.go 的 PluginState）。已实现（step4-plugins）。
 * 随程序带的和上传的一视同仁（11-27：网页不分来源）：都能卸载、被上传的同名插件替换。卸载了的随程序带的插件状态是 removed，
 * 插件页底部“可安装”列出它（POST /plugins/{id}/install）；上传的卸载了就不再列出。
 */
export type PluginState = {
  /** 插件编号。 */
  id: PluginName
  /**
   * 插件的种类：client 客户端插件（一种客户端的接法，例 Claude Code、Codex：地址、密钥位置、模型列表地址），
   * upstream 上游插件（一种上游号的连法，例 Anthropic、OpenAI：号、平台、模型）。插件页分两栏。
   */
  kind: "client" | "upstream"
  /** 客户端插件现在适用的客户端（客户端目录里的名字，例 ["cursor","opencode"]）；上游插件是空数组。插件页“编辑”能改。 */
  harnesses: string[]
  /** 名称。 */
  name: string
  note: string
  /** 插件目录里定的版本：preset（源码目录里那份）或上传的版本号（内容 SHA-256 前 16 位）。 */
  version: string
  /** 正在跑的程序里是哪一版；不在程序里是空串。 */
  running: string
  removed: boolean
  /** active 在用；pending 等编译、换进程；removing 卸载了、等换进程；removed 已卸载。 */
  status: "active" | "pending" | "removing" | "removed"
  /** 插件自己的版本（reg.Plugin.Version，例 1.0.0；state.json 记着装的是哪个版本）；没声明是空串。网页“版本”显示它。 */
  plugin_version: string
  /** 模拟的官方客户端名（reg.Plugin.Client，例 Claude Code）；不模拟官方客户端的插件是空串，网页不显示“模拟客户端”。 */
  client: string
  /** 选项 client_version 现在的值（默认值加插件设置）。网页“模拟客户端”写成 client 加它，例 Claude Code 2.1.358。 */
  client_version: string
  /** 检查更新（插件页按钮或 rosetta official check --save）查到的最新版；没查过是空串。比 client_version 新时标黄。 */
  latest: string
}

/**
 * GET /api/plugins —— 管理员。已实现。plugins 是编进本程序的插件（加号时能选的，按插件的 Order 排：Anthropic、OpenAI、Google，DeepSeek 最后）；
 * states 是插件目录里每个插件的状态（含等编译、卸载了的）；in_use 是每个插件（插件编号）在用的（启用的）号名。
 * POST /api/sync?plugin=… —— 管理员。已实现。马上给每个号拉一次模型清单（plugin 写插件编号；不写是全部插件），返回同样的格式。404 没有这个插件。
 */
export type Plugins = {
  plugins: Plugin[]
  states: PluginState[]
  in_use: Record<string, string[]>
  platforms: PlatformDoc[]
  /** 客户端插件现在接的地址：插件编号 → 地址（例 "POST /v1/responses"），按插件设置里的先后。 */
  paths: Record<string, string[]>
}

/**
 * GET /api/harnesses —— 登录。11-30 加（客户端目录，和平台目录对称）：每个客户端的名称、图标、颜色，和接它的客户端插件吃的格式
 * （claude、responses、chat；没有客户端插件接它时是空串）。“使用密钥”按它列客户端、给配置写法；插件页、请求记录显示客户端。
 */
export type HarnessDoc = PlatformDoc & { format: "" | "claude" | "responses" | "chat" }
export type Harnesses = { harnesses: HarnessDoc[] }

/**
 * GET /api/platforms —— 管理员。11-27 加（v4-plugin-eco，暂定名）。平台目录：编进本程序的全部插件声明过的平台的并集，
 * 按插件的先后、插件里平台的先后；同名平台取先声明的。插件改适用平台从这里选。GET /api/plugins 的 platforms 是同一份。
 */
export type Platforms = { platforms: PlatformDoc[] }

/**
 * POST /api/plugins 回 202 时的正文：收下的这一版（plugin 是插件编号）。同类型的插件已装时回 409 {error, exists: 插件编号, title: 名称}，
 * 确认后带 replace=true 再传一次就替换。
 */
export type PluginVersion = {
  id: string
  plugin: string
  /** 种类：client 客户端插件、upstream 上游插件（包里登记的是哪种转换器）。上传完网页切到这一种的标签。 */
  kind: PluginState["kind"]
  package: string
  title: string
  /** 包里声明的插件版本、模拟的官方客户端名。 */
  plugin_version: string
  client: string
  converters: string[]
  uploaded_at: string
  by: string
  files: number
  bytes: number
}

/** 操作日志的一条：谁、何时、哪个插件、哪个版本、结果。 */
export type PluginLogEntry = {
  at: string
  by: string
  /** upload 上传；remove 卸载；install 安装随程序带的插件；update 改名称、描述、适用平台；build 后台编译的结果。 */
  action: "upload" | "remove" | "install" | "update" | "build" | (string & {})
  plugin: string
  version: string
  ok: boolean
  result: string
}

/**
 * GET /api/plugins/{id} —— 管理员。已实现。插件详情（第二级页面），只管插件这一层（11-26 用户定：号的东西不在这里）。
 * id 是插件编号。程序里还没有的（等编译）plugin 是 null。404 没有这个插件。
 */
export type PluginDetail = {
  plugin: Plugin | null
  state: PluginState | null
  converters: Converters["converters"]
  /** 插件设置里宿主的键（地址、令牌地址、数 token）的 JSON Schema（config.HostSettings；11-26 v2-form 加）。 */
  host_schema: Record<string, unknown>
  /** 插件设置：value 是 JSON 值（没写是 null），base 是 rosetta.yaml 的 sha256（保存时带回）。 */
  settings: { value: Record<string, unknown> | null; base: string }
  /** 几个号在用它（含停用的）。 */
  accounts: number
  compile: CompileStatus | null
}

/**
 * PUT /api/plugins/{name}/settings —— 管理员。已实现。settings 是表单的 JSON 值（null 表示删掉这个插件的设置）。
 * 先跑和热加载同样的检查，不过回 400、不写；confirm 为假只回差异；为真写入。文件被改过回 409。
 */
export type SettingsSave = { settings: Record<string, unknown> | null; base: string; confirm: boolean }
export type SettingsSaved = {
  /** rosetta.yaml 的逐行差异，每行前面“ ”“-”“+”，“…”是省掉的没改的行；没改动是空串。 */
  diff: string
  before: string
  after: string
  written: boolean
  /** 写了以后文件的新 sha256（下次保存带它）。 */
  base: string
}

/** DELETE /api/plugins/{id} 回 409 时的正文：还在用它的号、写了插件设置没有。 */
export type PluginConflict = { error: string; accounts: string[]; settings: boolean }

/**
 * PATCH /api/plugins/{id} —— 管理员。11-27 加（v4-plugin-eco）。改名称、描述、适用平台（没写的不改），只改插件目录，不用重编；
 * 号、插件设置、请求记录都不动。名称 1 到 32 个字、不和别的插件重名；描述最多 200 个字，空串表示用插件声明的；
 * 适用平台从平台目录里选，至少一个。回 200 改后的插件。错误：400 不合规矩；404 没有这个插件；
 * 409 重名、去掉的平台有账号在用（PluginConflict，accounts 是在用的号）。
 * POST /api/plugins/{id}/install —— 管理员。装上卸载了的、随程序带的插件，回 202（同上传，后台安装）。
 */
export type PluginChange = { name?: string; note?: string; platforms?: string[]; auths?: AuthKind[]; harnesses?: string[] }

/** 检查更新表的一行（official.Source；rosetta.yaml 的 client_updates，v5-detail 暂定名）。 */
export type UpdateSource = { client: string; kind: "json" | "github"; url: string; prefix?: string; command?: string }
/** 检查更新的一行结果：客户端、rosetta 照的版本、最新版、查不到的原因。 */
export type UpdateRow = { client: string; ours: string; latest: string; error: string }
/**
 * GET /api/client-updates —— 管理员（v5-detail）。value 是 rosetta.yaml 写的表（没写是 null，用 defaults）；schema 是一行的 JSON Schema；
 * base 是文件 sha256（保存带回）；checked_at、clients 是上一次检查的结果。PUT 同路径 {value, base} 改表（null 删掉）；
 * POST /api/client-updates/check 按表查一次，回 {rows}。
 */
export type ClientUpdates = {
  value: UpdateSource[] | null
  defaults: UpdateSource[]
  schema: Record<string, unknown>
  base: string
  checked_at: string
  clients: Record<string, UpdateRow>
}

// ───────────────────────────── 用户 ─────────────────────────────

/** GET /api/users 的一项。已实现的字段照旧；标“待后端”的要新加。 */
export type User = {
  name: string
  admin: boolean
  enabled: boolean
  note: string
  keys: number
  /** 没过期的网页会话数。 */
  sessions: number
  locked_until: Stamp
  password_at: Stamp
  created_at: Stamp
  /** 待后端：设了密码、能登录网页（普通用户设了密码也能登录）。 */
  can_login?: boolean
}

/** GET /api/users —— 管理员。已实现。返回 {"users": User[]}。 */
export type Users = { users: User[] }

/**
 * POST /api/users —— 管理员。已实现；改动（待后端）：普通用户也能给密码（给了就能登录）。
 * 成功 201。错误：400 名字写法、密码太短、管理员没给密码；409 名字已有。
 */
export type NewUser = { name: string; admin: boolean; note: string; password: string }

/**
 * PATCH /api/users/{name} —— 管理员。已实现。只改写了的字段。去掉管理员标记或停用时踢掉他的会话。
 * 改动（待后端）：password 不再只限“设成管理员时”——给一个没密码的普通用户设密码也走这里。
 * 成功 204。错误：400；404。
 */
export type UserChange = { admin?: boolean; enabled?: boolean; note?: string; password?: string }

/**
 * PUT /api/users/{name}/password —— 管理员。已实现；改动（待后端）：普通用户有密码时也能改。
 * 正文 {"password"}。改完踢掉他的全部会话、清锁。成功 204。
 */
export type SetPassword = { password: string }

/** DELETE /api/users/{name} —— 管理员。已实现。连同他的 key 和会话。成功 204；404。 */

// ───────────────────────────── Key ─────────────────────────────

/** GET /api/keys 的一项。已实现的字段照旧；标“待后端”的要新加（web-v2 第七节）。 */
export type KeyItem = {
  name: string
  /** 主人；unassigned 是迁移时还没分配的。 */
  user: string
  created_at: Stamp
  /** 待后端（主密钥加密存，第 2-1 批）：打码的 key，例如 "rk-AbCd…wxyz"。建得早、没存明文的 key 为空。 */
  masked?: string
}

/**
 * GET /api/keys —— 登录。已实现（只有管理员）；改动（待后端）：普通用户只回自己的。返回 {"keys": KeyItem[]}。
 */
export type Keys = { keys: KeyItem[] }

/**
 * POST /api/keys —— 登录。已实现（只有管理员，同 rosetta key add）；改动（待后端）：普通用户能调，user 不写或写自己；写别人回 403。
 * key 不写时由服务端生成（rk- 加 32 个随机字节的 base64url）；写了是自己输入的（照 sub2api 的自定义密钥：至少 16 个字符，
 * 只能有字母、数字、_ -）。不管哪种，库里只存 sha256。
 * 回 201 和 NewKey；明文只在这一次回复里出现，网页显示一次给人复制。
 * 错误：400 名字写法、没写 user、自定义密钥写法；403 越权；404 用户不存在；409 名字已有、密钥已存在。
 */
export type CreateKey = { name: string; user?: string; key?: string }
export type NewKey = { name: string; user: string; key: string }

/** PATCH /api/keys/{name} —— 管理员。已实现。正文 {"user"}，改归另一个用户。成功 204；404。 */
export type MoveKey = { user: string }

/** DELETE /api/keys/{name} —— 登录。已实现（只有管理员）；改动（待后端）：普通用户能删自己的，删别人的回 403。成功 204；404。 */

// ───────────────────────────── 配置（只读） ─────────────────────────────

/**
 * GET /api/config —— 管理员。已实现（admin/plugins.go）。配置文件 rosetta.yaml 的加载状态。
 * 加载失败时旧配置接着用，last_error 不为空：网页每页顶上一条红色横幅，点进配置页看详情。
 */
export type ConfigStatus = {
  /** 第几次成功加载。 */
  version: number
  /** rosetta.yaml 的 sha256。 */
  hash: string
  loaded_at: Stamp
  /** 最近一次加载失败的原因；之后成功了就清空。 */
  last_error: string
  last_error_at: Stamp
  /** 加载尝试总次数、失败次数。 */
  attempts: number
  failures: number
}

/**
 * GET /api/converters —— 管理员。已实现（admin/admin.go）。编进本程序的转换器和它们的选项说明，不含凭据：上游转换器，
 * 和客户端转换器（11-30 客户端插件加；auth 是空串）。插件设置（第 2 层）、号的设置（第 3 层，只有上游转换器有）盖过这里的默认值。
 */
export type Converters = {
  converters: Array<{
    /** 实现名，例 codex。 */
    name: string
    /** 属于哪个插件（插件编号）。 */
    plugin: string
    /** 用这个转换器的号的认证方式（11-26 step4-accounts-ui 加）。号按插件、认证方式（兼容接口再加格式）找自己的转换器。客户端转换器是空串。 */
    auth: AuthKind | ""
    /** 吃哪种格式：claude、responses、gemini。 */
    format: string
    /** 选项的 JSON Schema（draft 2020-12）；每个字段的 default 是第 1 层默认值。 */
    schema: Record<string, unknown>
    /** 第 1 层默认值，字段名同 YAML。 */
    defaults: Record<string, unknown>
    /** 空着用官方原文的长文字（schema 的 x-original）的原文，和选项同形；“载入原文”用。没有时不写。 */
    originals?: Record<string, unknown>
  }>
}

/**
 * GET /api/compile —— 管理员。已实现（app/compile.go 的 CompileStatus）。后台编译的状态；组装根没给时回 404。
 */
export type CompileStatus = {
  enabled: boolean
  /** off 关着；idle 没事做；building 在编；failed 上次失败（同一份源码不再试）；handoff 在接班。 */
  state: "off" | "idle" | "building" | "failed" | "handoff" | (string & {})
  /** 正在跑的程序的源码哈希。 */
  running: string
  /** 正在跑的程序的构建清单；手工编的程序没有（null）。字段多，网页只取下面几个，其余原样显示。 */
  manifest: ({ built_at: string; steps: string; checks: string[] | null } & Record<string, unknown>) | null
  /** 在编的源码哈希。 */
  building?: string
  last_error?: string
  /** 上次编译结束的时刻（原样字符串）。 */
  last_at?: string
  /** 上次各步耗时。 */
  last_steps?: string
  pid: number
}

// ───────────────────────────── 接口一览 ─────────────────────────────

/** 谁能调：公开、任何登录的用户（普通用户只看自己的）、只有管理员。 */
export type Who = "公开" | "登录" | "管理员"

/** 状态：已实现（40fdf83 已有）、改动（已有，要加字段或改行为）、待后端（新接口）。 */
export type Status = "已实现" | "改动" | "待后端"

export type Endpoint = {
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE"
  path: string
  who: Who
  status: Status
  /** 正文和返回的类型名（本文件里的）。 */
  body?: string
  returns: string
  /** 来自哪一批（plan-order.md 第三节的批号）。 */
  batch?: string
}

/** 全部接口。后端照这张表实现；模拟数据（src/mocks/handlers.ts）也照它：少实现一个，类型检查就过不了。 */
/**
 * 版本号和更新（admin/system.go，照 sub2api 的 /admin/system/...）。
 * GET /api/system/version —— 登录的人都能调：版本号和装法。
 * install：release（GitHub Release 的程序包，能一键更新、回退）、docker（镜像，用 docker compose pull）、source（源码编的，用 git pull）。
 */
export type Install = "release" | "docker" | "source"
export type SystemVersion = { version: string; install: Install }
/** 一个 GitHub Release。version 带 v（例 v0.1.6）；notes 是这一版改了什么（每行“- 提交标题”）。 */
export type ReleaseInfo = { version: string; name: string; notes: string; published_at: string; url: string }
/** GET /api/system/check-updates[?force=true] —— 管理员。查最新版本，服务端记 20 分钟；查不成时 warning 写原因、回上次记的。 */
export type VersionCheck = {
  current: string
  latest: string
  has_update: boolean
  release: ReleaseInfo | null
  checked_at: string
  warning?: string
  install: Install
}
/** POST /api/system/update、POST /api/system/rollback {version} —— 管理员。换完程序要重启；已是最新时 up_to_date 为真。 */
export type UpdateResult = { version: string; need_restart: boolean; up_to_date?: boolean }
export type RollbackVersions = { versions: ReleaseInfo[] }

export const endpoints = [
  { method: "GET", path: "/setup", who: "公开", status: "已实现", returns: "Setup" },
  { method: "POST", path: "/login", who: "公开", status: "改动", body: "LoginRequest", returns: "204", batch: "普通用户能登录" },
  { method: "POST", path: "/logout", who: "公开", status: "已实现", returns: "204" },
  { method: "GET", path: "/whoami", who: "登录", status: "已实现", returns: "Me" },
  { method: "PUT", path: "/me/password", who: "登录", status: "已实现", body: "ChangeMyPassword", returns: "204" },

  { method: "GET", path: "/overview", who: "管理员", status: "已实现", returns: "Overview" },
  { method: "GET", path: "/dashboard", who: "管理员", status: "已实现", returns: "Dashboard", batch: "3-11" },
  { method: "GET", path: "/stats", who: "登录", status: "已实现", returns: "Stats", batch: "3-11" },
  { method: "GET", path: "/availability", who: "管理员", status: "已实现", returns: "Availability", batch: "3-11" },

  { method: "GET", path: "/accounts", who: "管理员", status: "已实现", returns: "Accounts" },
  { method: "POST", path: "/accounts", who: "管理员", status: "已实现", body: "ImportAccount", returns: "{id}" },
  { method: "PATCH", path: "/accounts/{id}", who: "管理员", status: "已实现", body: "AccountUpdate", returns: "204" },
  { method: "DELETE", path: "/accounts/{id}", who: "管理员", status: "已实现", returns: "204" },
  { method: "POST", path: "/accounts/batch", who: "管理员", status: "已实现", body: "AccountBatch", returns: "AccountBatchResult" },
  { method: "POST", path: "/accounts/check", who: "管理员", status: "已实现", body: "AccountCheck", returns: "CheckResult" },
  { method: "POST", path: "/accounts/import/preview", who: "管理员", status: "已实现", body: "ImportBody", returns: "ImportRows", batch: "v2-import" },
  { method: "POST", path: "/accounts/import", who: "管理员", status: "已实现", body: "ImportBody", returns: "ImportRows", batch: "v2-import" },
  { method: "POST", path: "/accounts/{id}/sync", who: "管理员", status: "已实现", returns: "AccountModels" },
  { method: "GET", path: "/suggested-map", who: "管理员", status: "已实现", returns: "SuggestedMap" },
  { method: "GET", path: "/accounts/{id}/models", who: "管理员", status: "已实现", returns: "AccountModels" },
  { method: "POST", path: "/accounts/{id}/probe", who: "管理员", status: "已实现", returns: "ProbeResult" },
  { method: "POST", path: "/accounts/{id}/use-card", who: "管理员", status: "已实现", returns: "CardResult", batch: "v3-credits" },
  { method: "POST", path: "/accounts/{id}/test", who: "管理员", status: "已实现", body: "TestRequest", returns: "TestResult" },
  { method: "POST", path: "/accounts/{id}/refresh", who: "管理员", status: "已实现", returns: "RefreshResult", batch: "v2-refresh" },
  { method: "POST", path: "/oauth/start", who: "管理员", status: "已实现", body: "OAuthStart", returns: "OAuthStarted", batch: "4-1" },
  { method: "POST", path: "/oauth/finish", who: "管理员", status: "已实现", body: "OAuthFinish", returns: "OAuthFinished", batch: "4-1" },

  { method: "GET", path: "/routing/rules", who: "管理员", status: "已实现", returns: "RoutingRules" },
  { method: "POST", path: "/routing/rules", who: "管理员", status: "已实现", body: "RoutingRuleInput", returns: "RoutingRules" },
  { method: "PUT", path: "/routing/rules/{id}", who: "管理员", status: "已实现", body: "RoutingRuleInput", returns: "RoutingRules" },
  { method: "DELETE", path: "/routing/rules/{id}", who: "管理员", status: "已实现", returns: "RoutingRules" },
  { method: "POST", path: "/routing/rules/reorder", who: "管理员", status: "已实现", body: "{ids:number[]}", returns: "RoutingRules" },
  { method: "POST", path: "/routing/simulate", who: "管理员", status: "已实现", body: "{model:string}", returns: "RoutingSimulation" },

  { method: "GET", path: "/requests", who: "登录", status: "已实现", returns: "RequestPage", batch: "3-11 加列、普通用户只看自己" },
  { method: "GET", path: "/requests/{seq}", who: "登录", status: "已实现", returns: "RequestDetail", batch: "3-11" },

  { method: "GET", path: "/plugins", who: "管理员", status: "已实现", returns: "Plugins" },
  { method: "POST", path: "/plugins", who: "管理员", status: "已实现", returns: "PluginVersion" },
  { method: "GET", path: "/plugins/log", who: "管理员", status: "已实现", returns: "{entries: PluginLogEntry[]}" },
  { method: "GET", path: "/plugins/{name}", who: "管理员", status: "已实现", returns: "PluginDetail" },
  { method: "DELETE", path: "/plugins/{name}", who: "管理员", status: "已实现", returns: "202；409 PluginConflict" },
  { method: "PUT", path: "/plugins/{name}/settings", who: "管理员", status: "已实现", returns: "SettingsSaved" },
  { method: "PATCH", path: "/plugins/{name}", who: "管理员", status: "已实现", body: "PluginChange", returns: "Plugin", batch: "v4-plugin-eco" },
  { method: "POST", path: "/plugins/{name}/install", who: "管理员", status: "已实现", returns: "202", batch: "v4-plugin-eco" },
  { method: "GET", path: "/platforms", who: "管理员", status: "已实现", returns: "Platforms", batch: "v4-plugin-eco" },
  { method: "GET", path: "/harnesses", who: "登录", status: "已实现", returns: "Harnesses", batch: "客户端目录（11-30）" },
  { method: "POST", path: "/sync", who: "管理员", status: "已实现", returns: "Plugins" },
  { method: "GET", path: "/client-updates", who: "管理员", status: "已实现", returns: "ClientUpdates", batch: "v5-detail" },
  { method: "PUT", path: "/client-updates", who: "管理员", status: "已实现", returns: "{base}", batch: "v5-detail" },
  { method: "POST", path: "/client-updates/check", who: "管理员", status: "已实现", returns: "{rows: UpdateRow[]}", batch: "v5-detail" },

  { method: "GET", path: "/users", who: "管理员", status: "改动", returns: "Users", batch: "加 can_login、today" },
  { method: "POST", path: "/users", who: "管理员", status: "改动", body: "NewUser", returns: "{name}", batch: "普通用户能有密码" },
  { method: "PATCH", path: "/users/{name}", who: "管理员", status: "改动", body: "UserChange", returns: "204", batch: "普通用户能有密码" },
  { method: "PUT", path: "/users/{name}/password", who: "管理员", status: "改动", body: "SetPassword", returns: "204", batch: "普通用户能有密码" },
  { method: "DELETE", path: "/users/{name}", who: "管理员", status: "已实现", returns: "204" },

  { method: "GET", path: "/keys", who: "登录", status: "改动", returns: "Keys", batch: "普通用户只看自己；2-1 加 masked" },
  { method: "POST", path: "/keys", who: "登录", status: "改动", body: "CreateKey", returns: "NewKey", batch: "普通用户建自己的" },
  { method: "PATCH", path: "/keys/{name}", who: "管理员", status: "已实现", body: "MoveKey", returns: "204" },
  { method: "DELETE", path: "/keys/{name}", who: "登录", status: "改动", returns: "204", batch: "普通用户删自己的" },

  { method: "GET", path: "/config", who: "管理员", status: "已实现", returns: "ConfigStatus" },
  { method: "GET", path: "/converters", who: "管理员", status: "已实现", returns: "Converters" },
  { method: "GET", path: "/compile", who: "管理员", status: "已实现", returns: "CompileStatus" },
  { method: "GET", path: "/system/version", who: "登录", status: "已实现", returns: "SystemVersion" },
  { method: "GET", path: "/system/check-updates", who: "管理员", status: "已实现", returns: "VersionCheck" },
  { method: "POST", path: "/system/update", who: "管理员", status: "已实现", returns: "UpdateResult" },
  { method: "GET", path: "/system/rollback-versions", who: "管理员", status: "已实现", returns: "RollbackVersions" },
  { method: "POST", path: "/system/rollback", who: "管理员", status: "已实现", body: "{version}", returns: "UpdateResult" },
  { method: "POST", path: "/system/restart", who: "管理员", status: "已实现", returns: "202" },
] as const satisfies readonly Endpoint[]

/** 一个接口的键，例如 "GET /accounts"。 */
export type EndpointKey = KeyOf<(typeof endpoints)[number]>
type KeyOf<E> = E extends { method: infer M extends string; path: infer P extends string } ? `${M} ${P}` : never
