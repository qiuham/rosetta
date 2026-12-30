/**
 * 模拟数据：一个像真的 rosetta——8 个平台（Anthropic、OpenAI、Google、DeepSeek、MiniMax、Z.ai、Moonshot、阿里云）、3 个客户端（Claude Code、Codex、
 * Antigravity CLI）、十几个号、几个用户和十几个 key、近 30 天的请求和 token、用量、冷却、模型清单、配置的加载状态。
 * 只在 npm run dev:mock 时加载，构建产物里没有它。接入类型的设置、路由规则各有自己的逻辑，见 types.ts、routing.ts。
 * 随机数用固定种子，每次打开看到的一样（时刻跟着现在走）。
 */
import type * as C from "@/api/contract"

// ───────────── 随机数 ─────────────

/** 固定种子的随机数（mulberry32）。 */
function rng(seed: number) {
  let a = seed >>> 0
  return () => {
    a = (a + 0x6d2b79f5) >>> 0
    let t = a
    t = Math.imul(t ^ (t >>> 15), t | 1)
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61)
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296
  }
}
const rand = rng(20261120)
const pick = <T,>(xs: readonly T[]) => xs[Math.floor(rand() * xs.length)]
/** 按权重挑一个。 */
function weighted<T>(items: readonly (readonly [T, number])[]): T {
  const total = items.reduce((n, [, w]) => n + w, 0)
  let r = rand() * total
  for (const [x, w] of items) {
    r -= w
    if (r <= 0) return x
  }
  return items[items.length - 1][0]
}

// ───────────── 时刻 ─────────────

export const MIN = 60_000
export const HOUR = 60 * MIN
export const DAY = 24 * HOUR
/** 北京时间比 UTC 早 8 小时。 */
const BJ = 8 * HOUR

/** 写成带 +08:00 的 RFC 3339。 */
export function stamp(ms: number | null | undefined): C.Stamp {
  if (ms === null || ms === undefined || ms === 0) return null
  const d = new Date(ms + BJ)
  const p = (n: number) => String(n).padStart(2, "0")
  return `${d.getUTCFullYear()}-${p(d.getUTCMonth() + 1)}-${p(d.getUTCDate())}T${p(d.getUTCHours())}:${p(d.getUTCMinutes())}:${p(d.getUTCSeconds())}+08:00`
}

/** 北京时间 ms 所在那一天的 0 点（unix 毫秒）。 */
export function bjDay(ms: number) {
  return Math.floor((ms + BJ) / DAY) * DAY - BJ
}

/** 整点。 */
export function bjHour(ms: number) {
  return Math.floor(ms / HOUR) * HOUR
}

const now0 = Date.now()

// ───────────── 平台、客户端和模型 ─────────────

const m = (slug: string, priority: number, min_version = "", visibility = "list"): C.ModelEntry => ({ slug, visibility, priority, min_version })

const inferenceSlot = (kind: C.AuthKind, capabilities: string[], default_windows?: number[]): C.CredentialSlot => {
  const oauth = kind === "oauth"
  return { id: oauth ? "oauth" : "api_key", title: oauth ? "OAuth" : "API Key", kind, flow: oauth ? "login" : "apikey",
    required: true, capabilities, purpose: oauth ? "账号登录、模型调用和模型清单" : "模型调用和模型清单", ...(default_windows ? { default_windows } : {}) }
}
const oauthSlot = (id: string, title: string, flow: C.OAuthFlow, capabilities: string[], purpose: string, default_windows?: number[]): C.CredentialSlot =>
  ({ id, title, kind: "oauth", flow, required: false, capabilities, purpose, ...(default_windows ? { default_windows } : {}) })


/** 一个平台（同后端的 admin.TypeDoc 加上模拟用的模型目录）。图标留空：网页画显示名的第一个字。 */
export type MockPlatform = {
  name: string
  title: string
  color: string
  /** 协议格式：平台的上游格式；多于一种时号上要选。 */
  formats: string[]
  auths: C.AuthKind[]
  /** 格式 → 默认地址。 */
  base_urls: Record<string, string>
  /** 产品/接入入口预设。 */
  presets: C.PresetDoc[]
  /** 模拟的官方客户端（客户端名）；不模拟时为空。 */
  simulates: string
  usage_scope?: string
  /** 模型目录（转换器选项里标了 x-catalog 的映射）：各号清单默认就是它。 */
  models: C.ModelEntry[]
  /** 号还没拉到清单时推荐的模型映射（reg.Platform.StartMap）。 */
  startMap: Record<string, string>
}

/** 平台，按后端的登记先后（Order）。 */
export const platformDefs: MockPlatform[] = [
  { name: "anthropic", title: "Anthropic", color: "#f97316", formats: ["claude"], auths: ["oauth", "apikey"],
    base_urls: { claude: "https://api.anthropic.com" }, simulates: "claude_code",
    presets: [
      { id: "claude_sub", title: "Claude 订阅", description: "Claude Pro/Max 订阅号（OAuth）", modes: [{ auth: "oauth", billing: "subscription" }], base_urls: { claude: "https://api.anthropic.com" }, key_prefix: "", slots: [inferenceSlot("oauth", ["inference", "models", "quota", "plan"], [300, 10080])] },
      { id: "anthropic_api", title: "Anthropic API", description: "Anthropic 官方 API Key，按量计费", modes: [{ auth: "apikey", billing: "metered" }], base_urls: { claude: "https://api.anthropic.com" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models"])] },
    ],
    models: [m("claude-opus-4-5", 1), m("claude-sonnet-4-5", 2), m("claude-haiku-4-5", 3)],
    startMap: {} },
  { name: "openai", title: "OpenAI", color: "#10b981", formats: ["responses"], auths: ["oauth"],
    base_urls: { responses: "https://chatgpt.com/backend-api/codex" }, simulates: "codex_cli",
    presets: [{ id: "chatgpt_codex", title: "ChatGPT / Codex", description: "ChatGPT / Codex 订阅号（OAuth）", modes: [{ auth: "oauth", billing: "subscription" }], base_urls: { responses: "https://chatgpt.com/backend-api/codex" }, key_prefix: "", slots: [inferenceSlot("oauth", ["inference", "models", "quota", "plan", "subscription_until"], [300, 10080])] }],
    models: [m("gpt-6.1-sol", 1, "0.150.0"), m("gpt-6.1-mini", 2, "0.150.0"), m("gpt-6.1-codex", 3, "0.160.0"), m("gpt-6-sol", 10, "0.120.0", "hide")],
    startMap: {} },
  { name: "google", title: "Google", usage_scope: "Gemini Models", color: "#a855f7", formats: ["antigravity"], auths: ["oauth"],
    base_urls: { antigravity: "https://daily-cloudcode-pa.googleapis.com" }, simulates: "antigravity_cli",
    presets: [{ id: "antigravity", title: "Antigravity", description: "Google Antigravity 订阅号（OAuth）", modes: [{ auth: "oauth", billing: "subscription" }], base_urls: { antigravity: "https://daily-cloudcode-pa.googleapis.com" }, key_prefix: "", slots: [inferenceSlot("oauth", ["inference", "models", "quota", "plan"], [300, 10080])] }],
    models: [m("gemini-3-pro", 1), m("gemini-3-flash", 2), m("gemini-4-neon-high", 3), m("claude-sonnet-5-5-high", 4), m("claude-opus-5-5-high", 5)],
    startMap: { "claude-opus-5-5": "claude-opus-5-5-high", "claude-sonnet-5-5": "claude-sonnet-5-5-high" } },
  { name: "deepseek", title: "DeepSeek", color: "#4d6bfe", formats: ["chat", "claude", "responses"], auths: ["apikey"],
    base_urls: { chat: "https://api.deepseek.com", claude: "https://api.deepseek.com/anthropic", responses: "https://api.deepseek.com" }, simulates: "",
    presets: [{ id: "deepseek_api", title: "DeepSeek API", description: "DeepSeek 官方 API Key，按量计费", modes: [{ auth: "apikey", billing: "metered" }], base_urls: { chat: "https://api.deepseek.com", claude: "https://api.deepseek.com/anthropic", responses: "https://api.deepseek.com" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models", "balance"])] }],
    models: [m("deepseek-v4", 1), m("deepseek-v4-reasoner", 2)],
    startMap: {} },
  { name: "minimax", title: "MiniMax", color: "#e2167e", formats: ["chat", "claude", "responses"], auths: ["apikey"],
    base_urls: { chat: "https://api.minimax.cn/v1", claude: "https://api.minimax.cn/anthropic", responses: "https://api.minimax.cn/v1" }, simulates: "",
    presets: [
      { id: "minimax_token_plan", title: "MiniMax Token Plan", description: "MiniMax 订阅套餐，使用套餐 API Key", modes: [{ auth: "apikey", billing: "subscription" }], base_urls: { chat: "https://api.minimax.cn/v1", claude: "https://api.minimax.cn/anthropic", responses: "https://api.minimax.cn/v1" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models", "quota"], [300, 10080]), oauthSlot("minimax_oauth", "MiniMax OAuth", "device", ["plan", "subscription_until"], "查询 MiniMax Token Plan 套餐等级和到期日")] },
      { id: "minimax_api", title: "MiniMax API", description: "MiniMax 开放平台按量计费 API Key", modes: [{ auth: "apikey", billing: "metered" }], base_urls: { chat: "https://api.minimax.cn/v1", claude: "https://api.minimax.cn/anthropic", responses: "https://api.minimax.cn/v1" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models"])] },
    ],
    models: [m("MiniMax-M4", 1), m("MiniMax-M3.1-Flash", 2)],
    startMap: {} },
  { name: "zai", title: "Z.ai", color: "#3859ff", formats: ["chat", "claude", "responses"], auths: ["apikey"],
    base_urls: { chat: "https://open.bigmodel.cn/api/coding/paas/v4", claude: "https://open.bigmodel.cn/api/anthropic", responses: "https://open.bigmodel.cn/api/v1" }, simulates: "",
    presets: [
      { id: "glm_coding_plan", title: "GLM Coding Plan", description: "智谱 GLM Coding Plan，使用套餐 API Key", modes: [{ auth: "apikey", billing: "subscription" }], base_urls: { chat: "https://open.bigmodel.cn/api/coding/paas/v4", claude: "https://open.bigmodel.cn/api/anthropic", responses: "https://open.bigmodel.cn/api/v1" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models", "quota", "plan", "subscription_until"], [300, 10080])] },
      { id: "zai_api", title: "Z.ai API", description: "Z.ai 开放平台按量计费 API Key", modes: [{ auth: "apikey", billing: "metered" }], base_urls: { chat: "https://open.bigmodel.cn/api/paas/v4", claude: "https://open.bigmodel.cn/api/anthropic", responses: "https://open.bigmodel.cn/api/v1" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models"])] },
    ],
    models: [m("glm-5.4", 1), m("glm-5.3", 2), m("glm-5.3-flash", 3)],
    startMap: {} },
  { name: "moonshot", title: "Moonshot", color: "#1783ff", formats: ["chat", "claude", "responses"], auths: ["apikey"],
    base_urls: { chat: "https://api.kimi.com/coding/v1", claude: "https://api.kimi.com/coding", responses: "https://api.kimi.com/coding/v1" }, simulates: "",
    presets: [
      { id: "kimi_code", title: "Kimi Code", description: "Kimi Code 订阅套餐（api.kimi.com/coding）", modes: [{ auth: "apikey", billing: "subscription" }], base_urls: { chat: "https://api.kimi.com/coding/v1", claude: "https://api.kimi.com/coding", responses: "https://api.kimi.com/coding/v1" }, key_prefix: "sk-kimi-", slots: [inferenceSlot("apikey", ["inference", "models", "quota", "plan"], [300, 43200])] },
      { id: "moonshot_api", title: "Moonshot API", description: "Moonshot 开放平台按量计费", modes: [{ auth: "apikey", billing: "metered" }], base_urls: { chat: "https://api.moonshot.cn/v1", claude: "https://api.moonshot.cn/anthropic", responses: "https://api.moonshot.cn/v1" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models"])] },
    ],
    models: [m("k3.1-pro", 1), m("k3.2-flash", 2), m("k3-256k", 3)],
    startMap: {} },
  { name: "aliyun", title: "阿里云", color: "#1c54e3", formats: ["chat", "claude", "responses"], auths: ["apikey"],
    base_urls: { chat: "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", claude: "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic", responses: "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1" }, simulates: "",
    presets: [
      { id: "bailian_token_plan", title: "百炼 Token Plan", description: "阿里云百炼 Token Plan（个人/团队），套餐 API Key；额度查询需授权阿里云 OAuth", modes: [{ auth: "apikey", billing: "subscription" }], base_urls: { chat: "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", claude: "https://token-plan.cn-beijing.maas.aliyuncs.com/apps/anthropic", responses: "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1" }, key_prefix: "sk-sp-", slots: [inferenceSlot("apikey", ["inference", "models"]), oauthSlot("aliyun_oauth", "阿里云 OAuth", "redirect", ["quota", "plan", "subscription_until"], "查询百炼 Token Plan 额度和套餐", [300, 10080])] },
      { id: "bailian_api", title: "百炼 API", description: "阿里云百炼按量计费（DashScope）", modes: [{ auth: "apikey", billing: "metered" }], base_urls: { chat: "https://dashscope.aliyuncs.com/compatible-mode/v1", claude: "https://dashscope.aliyuncs.com/apps/anthropic", responses: "https://dashscope.aliyuncs.com/compatible-mode/v1" }, key_prefix: "", slots: [inferenceSlot("apikey", ["inference", "models"])] },
      { id: "qianwen_token_plan", title: "千问 Token Plan", description: "千问 AI 平台 Token Plan（qianwenaiapi.com）", modes: [{ auth: "apikey", billing: "subscription" }], base_urls: { chat: "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1", claude: "https://token-plan.maas.qianwenaiapi.com/apps/anthropic", responses: "https://token-plan.maas.qianwenaiapi.com/compatible-mode/v1" }, key_prefix: "sk-sp-", slots: [inferenceSlot("apikey", ["inference", "models"])] },
      { id: "qwencloud_token_plan", title: "Qwen Cloud Token Plan", description: "Qwen Cloud Token Plan（国际站）", modes: [{ auth: "apikey", billing: "subscription" }], base_urls: { chat: "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1", claude: "https://token-plan.maas.qwencloudapi.com/apps/anthropic", responses: "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1" }, key_prefix: "sk-sp-", slots: [inferenceSlot("apikey", ["inference", "models"])] },
    ],
    models: [m("qwen4-max", 1), m("qwen3.8-flash", 2), m("deepseek-v4", 3), m("glm-5.3", 4), m("kimi-k3", 5)],
    startMap: {} },
]

/** 一个客户端（同后端的 admin.TypeDoc）。 */
export type MockClient = { name: string; title: string; color: string; format: string; paths: string[] }

/** 客户端，按后端的登记先后（Order）。 */
export const clientDefs: MockClient[] = [
  { name: "claude_code", title: "Claude Code", color: "#d97757", format: "claude", paths: ["POST /v1/messages", "POST /v1/messages/count_tokens"] },
  { name: "codex_cli", title: "Codex", color: "#10b981", format: "responses", paths: ["POST /v1/responses", "POST /responses"] },
  { name: "antigravity_cli", title: "Antigravity CLI", color: "#a855f7", format: "chat", paths: ["POST /v1/chat/completions", "POST /chat/completions"] },
]

export const platformOf = (name: string) => platformDefs.find((p) => p.name === name)

// ───────────── 账号 ─────────────

export type MockAccount = {
  id: string
  platform: string
  preset?: string
  billing?: C.BillingKind
  /** 模拟的已授权非推理 OAuth 槽位。 */
  extraSlots?: string[]
  auth: C.AuthKind
  /** 几种格式的平台（DeepSeek）的号的上游格式；别的平台为空。 */
  format: string
  enabled: boolean
  /** 人工暂停（enabled 为假）：不接请求，令牌刷新、查额度、拉清单照做。 */
  paused: boolean
  createdAt: number
  credentialState: string
  expiresAt: number | null
  /** 摘除（冷却）到什么时候、原因、哪条错误规则定的；kind 是核心的摘除种类（quota、rate_limit）。 */
  cooldown: { until: number; reason: string; rule: string; kind: string } | null
  /** scope 同 UsageWindow：空是整个号；Google 号是组名或模型名。 */
  usage: { scope?: string; minutes: number; percent: number; resetAt: number }[]
  /** 上游停用这个号的原因；启用着、暂停着时为空。 */
  disabledReason: string
  email: string
  keyHint: string
  maxConcurrency: number
  /** 模拟的“现在占着的并发”：模拟路由时算“并发已满”用。 */
  inUse: number
  /** 这个号拉到的模型清单；不写是平台的模型目录。 */
  models?: string[]
  modelsError: string
  fetchedAt: number
  /** 上次刷新令牌的时刻、失败原因（空是成功）。 */
  refreshedAt: number | null
  refreshError: string
  /** 重置卡（张数、最早到期）和 API key 号的账户余额。没有时不写。 */
  credits?: { cards: number; expiresAt: number | null; balance: number | null; currency?: string }
  /** 订阅到期时刻。没有时不写。 */
  subscriptionUntil?: number
  /** 订阅套餐的显示名。没有时不写。 */
  plan?: string
}

/** 模型目录里显示的模型（隐藏的不算）。 */
const shown = (p: MockPlatform) => p.models.filter((x) => x.visibility !== "hide").map((x) => x.slug)

/**
 * 号的额度：Google 号照查额度的回复按组分（Gemini Models、Claude and GPT models，各 5 小时、每周），再加每个模型的
 * （窗口长度 0）；别的号是整个号的两个窗口。base 是两个窗口（5 小时、每周），不多取随机数（别的模拟数据不变）。
 */
function usageFor(platform: string, base: MockAccount["usage"]): MockAccount["usage"] {
  if (platform !== "google") return base
  const [five, week] = base
  const claude = [{ ...five, scope: "Claude and GPT models", percent: Math.round(five.percent / 3) }, { ...week, scope: "Claude and GPT models", percent: Math.round(week.percent / 4) }]
  const gemini = [{ ...five, scope: "Gemini Models" }, { ...week, scope: "Gemini Models" }]
  const models = ["gemini-4-neon-high", "gemini-3.8-flash-high", "claude-opus-5-5-high", "claude-sonnet-5-5-medium"].map((slug) =>
    ({ scope: slug, minutes: 0, percent: slug.startsWith("gemini") ? five.percent : claude[0].percent, resetAt: five.resetAt }))
  return [...claude, ...gemini, ...models]
}

function account(id: string, platform: string, auth: C.AuthKind, opts: Partial<MockAccount> = {}): MockAccount {
  const oauth = auth === "oauth"
  const name = id.replace(/\d+$/, "")
  const p = platformOf(platform)
  const pr = p?.presets.find((x) => x.modes.some((m) => m.auth === auth))
  const mode = pr?.modes.find((m) => m.auth === auth)
  const billing: C.BillingKind = opts.billing ?? mode?.billing ?? (oauth ? "subscription" : "metered")
  return {
    id, platform, preset: opts.preset ?? pr?.id ?? "", billing,
    extraSlots: opts.extraSlots ?? [],
    auth, format: "", enabled: true, paused: false,
    createdAt: now0 - (20 + Math.floor(rand() * 60)) * DAY,
    credentialState: "ok",
    expiresAt: oauth ? now0 + Math.floor((0.5 + rand() * 9) * DAY) : null,
    cooldown: null,
    usage: oauth ? usageFor(platform, [
      { minutes: 300, percent: Math.round(rand() * 70), resetAt: now0 + Math.floor((0.2 + rand() * 4.6) * HOUR) },
      { minutes: 10080, percent: Math.round(10 + rand() * 60), resetAt: now0 + Math.floor((0.5 + rand() * 6) * DAY) },
    ]) : [],
    email: oauth ? `${name}-${id.slice(-2)}@team.example.com` : "",
    keyHint: oauth ? "" : `sk-…${id.slice(-2)}7f`,
    disabledReason: "",
    maxConcurrency: oauth ? 3 : 0,
    inUse: 0,
    modelsError: "", fetchedAt: now0 - Math.floor(rand() * 5 * HOUR),
    refreshedAt: oauth ? now0 - Math.floor(rand() * 8 * HOUR) : null, refreshError: "",
    ...opts,
  }
}

export const accounts: MockAccount[] = [
  account("cx01", "openai", "oauth", { plan: "Pro 20x", credits: { cards: 1, expiresAt: now0 + 5 * DAY, balance: null }, subscriptionUntil: now0 + 18 * DAY + 5 * HOUR }),
  account("cx02", "openai", "oauth", { plan: "Plus", cooldown: { until: now0 + 52 * MIN, reason: "window_exhausted", rule: "openai.429-usage-limit", kind: "quota" },
    usage: [{ minutes: 300, percent: 100, resetAt: now0 + 52 * MIN }, { minutes: 10080, percent: 88, resetAt: now0 + 2 * DAY + 3 * HOUR }] }),
  account("cx03", "openai", "oauth", { credentialState: "relogin", usage: [], modelsError: "令牌已失效，需要重新授权", refreshError: "授权已撤销" }),
  account("cx04", "openai", "oauth", { plan: "Team", subscriptionUntil: now0 + 2 * DAY + 13 * HOUR, usage: [{ minutes: 300, percent: 78, resetAt: now0 + 2.5 * HOUR }, { minutes: 10080, percent: 52, resetAt: now0 + 3.7 * DAY }] }),
  // 并发上限 1、正占着：模拟路由时它是“首选”但并发已满，warnings 里有提示。
  account("cx05", "openai", "oauth", { plan: "Pro 5x", maxConcurrency: 1, inUse: 1, subscriptionUntil: now0 - DAY }),
  // 人工暂停（7 天内订阅到期标黄）。
  account("cx06", "openai", "oauth", { enabled: false, paused: true, subscriptionUntil: now0 + 5 * DAY + 2 * HOUR }),
  // 只查到每周、没有 5 小时窗口（卡片上 5 小时一行条是空的、写 —）。
  account("cl01", "anthropic", "oauth", { plan: "Max 20x", credits: { cards: 4, expiresAt: now0 + 3 * DAY + 14 * HOUR + 30 * MIN, balance: null }, usage: [{ minutes: 10080, percent: 43, resetAt: now0 + 2 * DAY + 13 * HOUR + 20 * MIN }] }),
  account("cl02", "anthropic", "oauth", { plan: "Team 6.25x", usage: [{ minutes: 300, percent: 91, resetAt: now0 + 1.4 * HOUR }, { minutes: 10080, percent: 47, resetAt: now0 + 4.2 * DAY }] }),
  // 号的设置里改了模型映射（见 accountSettings）：模拟路由 claude-haiku-4-5 时 upstream_model 是 claude-sonnet-4-5。
  account("an01", "anthropic", "apikey", { maxConcurrency: 8 }),
  account("an02", "anthropic", "apikey", { cooldown: { until: now0 + 6 * MIN, reason: "rate_limited", rule: "anthropic.429", kind: "rate_limit" } }),
  account("an03", "anthropic", "apikey", { enabled: false, disabledReason: "disable: TOS_VIOLATION" }),
  account("ag01", "google", "oauth", { plan: "Ultra", models: [...shown(platformOf("google")!), "gemini-5-pro"] }),
  account("ag02", "google", "oauth", { plan: "Pro", refreshError: "连接刷新地址失败", usage: usageFor("google", [{ minutes: 300, percent: 93, resetAt: now0 + 1.2 * HOUR }, { minutes: 10080, percent: 61, resetAt: now0 + 4 * DAY }]) }),
  // 清单里没有 Claude：模拟路由 claude-* 时它“不接这个模型”。
  account("ag03", "google", "oauth", { credentialState: "needs_human", refreshError: "原因未知", models: ["gemini-3-pro", "gemini-3-flash", "gemini-4-neon-high"] }),
  // API key 号的账户余额：余额够、偏低（黄）、不足（红）、没查过。
  account("ds01", "deepseek", "apikey", { format: "claude", maxConcurrency: 20, credits: { cards: 0, expiresAt: null, balance: 23.5, currency: "CNY" } }),
  account("ds02", "deepseek", "apikey", { format: "chat", enabled: false, paused: true }),
  account("ds04", "deepseek", "apikey", { format: "responses", maxConcurrency: 10, credits: { cards: 0, expiresAt: null, balance: 6.42, currency: "CNY" } }),
  account("ds05", "deepseek", "apikey", { format: "claude", credits: { cards: 0, expiresAt: null, balance: 0.31, currency: "USD" } }),
  account("ds03", "deepseek", "apikey", { format: "claude" }),
]

/** 这个号拉到的模型清单（凭据要重新登录的号拉不到）。 */
export function modelsOf(a: MockAccount): string[] {
  if (a.credentialState === "relogin") return []
  return a.models ?? shown(platformOf(a.platform)!)
}

/**
 * 号的设置（第 3 层）：网页改了存在这里（模拟数据只在内存里）。一开始有几个号自己写了项，卡片上显示“改了 N 项”。
 */
export const accountSettings = new Map<string, C.AccountSettings>([
  ["an01", { options: JSON.stringify({ model_map: { "claude-haiku-4-5": "claude-sonnet-4-5" } }) }],
  ["cx04", { note: "团队主号", proxy: "socks5://127.0.0.1:1080" }],
  ["ds01", { options: JSON.stringify({ headers: [{ name: "X-Trace", value: "rosetta" }] }) }],
  ["ds04", { note: "夜间批量用", disable_cooling: true }],
])

// ───────────── 用户和 key ─────────────

export type MockUser = { name: string; admin: boolean; enabled: boolean; note: string; password: boolean; createdAt: number; passwordAt: number; lockedUntil: number }
export type MockKey = { name: string; user: string; createdAt: number; secret: string | null }

const user = (name: string, admin: boolean, note: string, password = true, enabled = true): MockUser =>
  ({ name, admin, enabled, note, password, createdAt: now0 - (30 + Math.floor(rand() * 60)) * DAY, passwordAt: password ? now0 - Math.floor(rand() * 20) * DAY : 0, lockedUntil: 0 })

export const users: MockUser[] = [
  user("ann", true, "网关管理员"),
  user("lily", true, "值班管理员"),
  user("bob", false, "研究组，Claude Code 日常用"),
  user("carol", false, "产品组"),
  user("dave", false, "后端服务调用，不登录网页", false),
  user("ci", false, "持续集成的机器人", false),
  user("amy", false, "实习，暂停使用", true, false),
  user("unassigned", false, "迁移时建的", false),
]

/** 生成一个像真的 key 明文。 */
export function newSecret() {
  const abc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
  let s = "rk-"
  for (let i = 0; i < 43; i++) s += abc[Math.floor(Math.random() * abc.length)]
  return s
}

const key = (name: string, owner: string, opts: Partial<MockKey> = {}): MockKey =>
  ({ name, user: owner, createdAt: now0 - Math.floor((2 + rand() * 50) * DAY), secret: newSecretSeeded(), ...opts })

function newSecretSeeded() {
  const abc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
  let s = "rk-"
  for (let i = 0; i < 43; i++) s += abc[Math.floor(rand() * abc.length)]
  return s
}

export const keys: MockKey[] = [
  key("ann-laptop", "ann"),
  key("ann-ci", "ann"),
  key("lily-laptop", "lily"),
  key("bob-laptop", "bob"),
  key("bob-desk", "bob"),
  key("bob-ci", "bob"),
  key("carol-laptop", "carol"),
  key("carol-ipad", "carol"),
  key("dave-server", "dave"),
  key("dave-batch", "dave"),
  key("ci-runner", "ci"),
  key("ci-nightly", "ci"),
  key("amy-laptop", "amy"),
  key("old-shared", "unassigned", { secret: null }),
]

// ───────────── 请求 ─────────────

export type MockRequest = {
  seq: number
  at: number
  requestId: string
  key: string
  user: string
  model: string
  /** 最后一次尝试的号的平台。 */
  platform: string
  account: string
  attempts: number
  status: number
  outcome: C.Outcome
  /** 上游错误类型（只有号卡片的最近请求格用）。 */
  errorCode: string
  durationMs: number
  /** 流式成功请求的首字耗时；非流式、失败为 null。 */
  firstTokenMs: number | null
  /** 4 个 token 数；拿不到用量（出错、中途断开）时 null。 */
  tokens: { input: number; cacheRead: number; cacheWrite: number; output: number } | null
}

/** 各 key 用哪些模型、多常用。 */
const keyHabits: Record<string, readonly (readonly [string, number])[]> = {
  "ann-laptop": [["gpt-6.1-sol", 5], ["claude-opus-4-5", 2], ["gemini-3-pro", 1]],
  "ann-ci": [["gpt-6.1-mini", 3], ["deepseek-v4", 2]],
  "lily-laptop": [["claude-sonnet-4-5", 3], ["gpt-6.1-sol", 1]],
  "bob-laptop": [["gpt-6.1-sol", 6], ["gpt-6.1-codex", 3], ["claude-sonnet-4-5", 2]],
  "bob-desk": [["gpt-6.1-sol", 3], ["gemini-3-pro", 2]],
  "bob-ci": [["gpt-6.1-mini", 4]],
  "carol-laptop": [["claude-sonnet-4-5", 3], ["claude-sonnet-5-5", 1], ["gemini-3-flash", 2]],
  "carol-ipad": [["gemini-3-flash", 2], ["deepseek-v4-reasoner", 1]],
  "dave-server": [["deepseek-v4", 6], ["deepseek-v4-reasoner", 2]],
  "dave-batch": [["deepseek-v4", 3], ["claude-haiku-4-5", 3], ["deepseek-v4", 2]],
  "ci-runner": [["gpt-6.1-mini", 5], ["claude-haiku-4-5", 2]],
  "ci-nightly": [["gpt-6.1-codex", 2]],
  "amy-laptop": [["gpt-6.1-sol", 1]],
  "old-shared": [["claude-sonnet-4-5", 1]],
}
const keyActivity: readonly (readonly [string, number])[] = [
  ["bob-laptop", 22], ["ann-laptop", 14], ["dave-server", 16], ["ci-runner", 12], ["carol-laptop", 9], ["bob-desk", 6],
  ["lily-laptop", 4], ["dave-batch", 5], ["ann-ci", 3], ["bob-ci", 3], ["ci-nightly", 2], ["carol-ipad", 2], ["old-shared", 1],
]

/** 模型是哪个平台的：按各平台的模型目录找；Google 的清单里有 Claude（号上的映射把 claude-sonnet-5-5 换成 -high）。 */
function platformOfModel(model: string) {
  return platformDefs.find((u) => u.models.some((x) => x.slug === model))?.name ?? "anthropic"
}

/** 一天里各小时（北京时间）的忙闲。 */
const hourCurve = [0.15, 0.1, 0.08, 0.06, 0.06, 0.08, 0.15, 0.3, 0.6, 0.9, 1, 1, 0.85, 0.9, 1, 1, 0.95, 0.85, 0.7, 0.6, 0.55, 0.5, 0.4, 0.25]

/** 有过故障的时段：平台、开始、结束、失败率。 */
const incidents = [
  { platform: "google", from: now0 - 12 * DAY - 5 * HOUR, to: now0 - 12 * DAY + 2 * HOUR, fail: 0.45 },
  { platform: "openai", from: now0 - 4 * DAY - 2 * HOUR, to: now0 - 4 * DAY - HOUR, fail: 0.25 },
  { platform: "deepseek", from: now0 - 2 * DAY - 3 * HOUR, to: now0 - 2 * DAY, fail: 0.07 },
  { platform: "anthropic", from: now0 - 22 * DAY, to: now0 - 21.6 * DAY, fail: 0.12 },
]

function genRequests(): MockRequest[] {
  const out: MockRequest[] = []
  const start = bjHour(now0 - 30 * DAY)
  let seq = 1
  for (let h = start; h <= now0; h += HOUR) {
    const bjH = new Date(h + BJ).getUTCHours()
    const weekday = new Date(h + BJ).getUTCDay()
    const busy = hourCurve[bjH] * (weekday === 0 || weekday === 6 ? 0.45 : 1)
    const n = Math.round(busy * (22 + rand() * 14))
    for (let i = 0; i < n; i++) {
      const at = h + Math.floor(rand() * HOUR)
      if (at > now0) continue
      out.push(genOne(seq++, at))
    }
  }
  out.sort((a, b) => a.at - b.at || a.seq - b.seq)
  return out
}

/** 对数正态的随机数：中位数 median，分散程度 sigma。延迟这类“多数快、少数很慢”的分布用它。 */
function logNormal(median: number, sigma: number) {
  const u = Math.max(rand(), 1e-9)
  const v = rand()
  const z = Math.sqrt(-2 * Math.log(u)) * Math.cos(2 * Math.PI * v)
  return median * Math.exp(sigma * z)
}

function genOne(seq: number, at: number): MockRequest {
  const k = weighted(keyActivity)
  const owner = keys.find((x) => x.name === k)!.user
  const sent = weighted(keyHabits[k])
  const platform = platformOfModel(sent)
  // 客户端写的模型名：一部分 key 写别名（gpt-6.1 由规则改成 gpt-6.1-sol）。
  const model = sent === "gpt-6.1-sol" && rand() < 0.3 ? "gpt-6.1" : sent
  const upstreamModel = platformOf(platform)!.startMap[sent] ?? sent
  const pool = accounts.filter((a) => a.platform === platform && a.enabled && a.credentialState === "ok")
  const chosen = pick(pool.length ? pool : accounts.filter((a) => a.platform === platform))
  const acct = chosen.id
  const inc = incidents.find((x) => x.platform === platform && at >= x.from && at < x.to)
  const r = rand()
  let outcome: C.Outcome = "ok"
  let status = 200
  let errorCode = ""
  if (inc && r < inc.fail) [outcome, status, errorCode] = ["upstream_error", pick([500, 502, 529]), pick(["server_error", "overloaded", "stream_disconnected"])]
  else if (r < 0.004) [outcome, status, errorCode] = ["upstream_error", pick([500, 529]), pick(["server_error", "overloaded"])]
  else if (r < 0.014) [outcome, status, errorCode] = ["quota", 429, "usage_limit_reached"]
  else if (r < 0.022) [outcome, status, errorCode] = ["client_error", 400, "invalid_request_error"]
  else if (r < 0.028) [outcome, status, errorCode] = ["client_gone", 0, ""]
  else if (r < 0.029) [outcome, status, errorCode] = ["no_account", 503, "all_accounts_cooling"]
  const big = sent.includes("opus") || sent.includes("pro") || sent.includes("sol")
  const thinking = sent.includes("reasoner") || sent.includes("thinking") || sent.includes("sol") || upstreamModel !== sent
  // 首字：中位数小模型 0.9 秒、大模型 2.2 秒、推理模型再乘 2.5；少数拖到几十秒。总耗时 = 首字 + 输出 ÷ 每秒 token（35 到 140）。
  const ttft = Math.round(Math.min(90_000, logNormal((big ? 2200 : 900) * (thinking ? 2.5 : 1), 0.75)))
  const output = Math.round(200 + rand() * (big ? 6000 : 2500))
  const tps = 35 + rand() * 105
  let durationMs: number
  if (outcome === "ok") durationMs = Math.round(ttft + (output / tps) * 1000 + logNormal(120, 0.5))
  else if (outcome === "client_gone") durationMs = Math.round(ttft + rand() * 20_000)
  else durationMs = Math.round(logNormal(errorCode === "stream_disconnected" ? 25_000 : 900, 0.8))
  // token：只有成功的请求有用量。输入 2 万到 15 万，多数命中缓存（70% 到 97%），少量写缓存。
  let tokens: MockRequest["tokens"] = null
  if (outcome === "ok") {
    const prompt = Math.round(20_000 + rand() * 130_000)
    const cacheRead = Math.round(prompt * (0.7 + rand() * 0.27))
    const cacheWrite = Math.round((prompt - cacheRead) * rand() * 0.6)
    tokens = { input: prompt - cacheRead - cacheWrite, cacheRead, cacheWrite, output }
  }
  return {
    seq, at, requestId: `req_${Math.floor(rand() * 2 ** 48).toString(16).padStart(12, "0")}${seq.toString(16)}`,
    key: k, user: owner, model, platform, account: acct,
    attempts: outcome === "upstream_error" && rand() < 0.5 ? 2 : 1,
    status, outcome, errorCode, durationMs, firstTokenMs: outcome === "ok" && seq % 7 !== 0 ? ttft : null, tokens,
  }
}

export const requests: MockRequest[] = genRequests()

/** 30 天以前的每天每个平台的可用率（只给状态条用，按天的请求数和成功数）。 */
export const olderDays: Record<string, { ok: number; failed: number }[]> = Object.fromEntries(
  platformDefs.map((u) => [u.name, Array.from({ length: 60 }, (_, i) => {
    const total = Math.round(150 + rand() * 300)
    const bad = u.name === "google" && i === 17 ? 0.08 : u.name === "openai" && i === 41 ? 0.03 : rand() * 0.005
    return { ok: Math.round(total * (1 - bad)), failed: Math.round(total * bad) }
  })]),
)

// ───────────── 配置 ─────────────

/** rosetta.yaml 的加载状态（模拟时把 lastError 改成非空，能看到每页顶上的横幅）。默认没有错误。 */
export const configState = {
  version: 7,
  hash: "bce52f31df24cda4913003f317735f61d048176753edcb209840c2b277c3b22a",
  loadedAt: now0 - 3 * HOUR - 12 * MIN,
  lastError: "",
  lastErrorAt: 0,
  attempts: 9,
  failures: 2,
}

// ───────────── 会话 ─────────────

const sessionKey = "rosetta-mock-user"

/** 模拟的登录状态，存在 sessionStorage：刷新页面不掉线。 */
export const session = {
  get(): string | null {
    try {
      return sessionStorage.getItem(sessionKey)
    } catch {
      return null
    }
  },
  set(name: string | null) {
    try {
      if (name) sessionStorage.setItem(sessionKey, name)
      else sessionStorage.removeItem(sessionKey)
    } catch {
      // 无痕窗口不让存：只在这一页里有效。
    }
  },
}
