/**
 * 模拟数据：一个像真的 rosetta——4 个插件的十几个号、几个用户和十几个 key、近 30 天的请求和 token、用量、冷却、
 * 模型清单、配置的加载状态。只在 npm run dev:mock 时加载，构建产物里没有它。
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

// ───────────── 插件和模型 ─────────────

type PluginDef = { name: string; title: string; note: string; auths: C.AuthKind[]; formats: string[]; base_urls: Record<string, string>; models: C.ModelEntry[]; platforms: C.PlatformDoc[] }

/** 模拟的平台：不带图标（网页画显示名的第一个字），颜色同后端。 */
const pf = (name: string, title: string, color: string): C.PlatformDoc => ({ name, title, icon: "", icon_dark: "", color })

/** 平台目录（同后端 platform.Catalog：框架预置的 8 个，v5-deepseek）。 */
export const platformCatalog: C.PlatformDoc[] = [pf("anthropic", "Anthropic", "#f97316"), pf("openai", "OpenAI", "#10b981"),
  pf("antigravity", "Antigravity", "#a855f7"), pf("deepseek", "DeepSeek", "#4d6bfe"), pf("kimi", "Kimi", "#1783ff"), pf("zhipu", "智谱", "#3859ff"),
  pf("minimax", "MiniMax", "#f23f5d"), pf("openrouter", "OpenRouter", "#6566f1")]
const cat = (name: string) => platformCatalog.find((p) => p.name === name)!

const m = (slug: string, priority: number, min_version = "", visibility = "list"): C.ModelEntry => ({ slug, visibility, priority, min_version })

export const pluginDefs: PluginDef[] = [
  { name: "openai", title: "OpenAI", note: "", auths: ["oauth"], formats: [], base_urls: { responses: "https://chatgpt.com/backend-api/codex" },
    platforms: [cat("openai")], models: [m("gpt-6.1-sol", 1, "0.150.0"), m("gpt-6.1-mini", 2, "0.150.0"), m("gpt-6.1-codex", 3, "0.160.0"), m("gpt-6-sol", 10, "0.120.0", "hide")] },
  { name: "anthropic", title: "Anthropic", note: "", auths: ["oauth", "apikey"], formats: [], base_urls: { claude: "https://api.anthropic.com" },
    platforms: [cat("anthropic")], models: [m("claude-opus-4-5", 1), m("claude-sonnet-4-5", 2), m("claude-haiku-4-5", 3)] },
  { name: "google", title: "Google", note: "", auths: ["oauth"], formats: [], base_urls: { antigravity: "https://daily-cloudcode-pa.googleapis.com" },
    platforms: [cat("antigravity")], models: [m("gemini-3-pro", 1), m("gemini-3-flash", 2), m("claude-sonnet-4-5", 3)] },
  { name: "deepseek", title: "DeepSeek", note: "", auths: ["apikey"], formats: ["chat", "claude", "responses"],
    base_urls: { claude: "https://api.deepseek.com/anthropic", chat: "https://api.deepseek.com", responses: "https://api.deepseek.com" },
    platforms: [cat("deepseek")], models: [m("deepseek-v4", 1), m("deepseek-v4-reasoner", 2)] },
]

// ───────────── 账号 ─────────────

export type MockAccount = {
  id: string
  plugin: string
  auth: C.AuthKind
  enabled: boolean
  createdAt: number
  credentialState: string
  expiresAt: number | null
  cooldown: { until: number; reason: string; rule: string } | null
  /** scope 同 UsageWindow：空是整个号；Google 号是组名或模型名。 */
  usage: { scope?: string; minutes: number; percent: number; resetAt: number }[]
  disabledReason: string
  email: string
  keyHint: string
  maxConcurrency: number
  modelsError: string
  fetchedAt: number
  /** 上次刷新令牌的时刻、失败原因（空是成功）。11-26 v2-refresh 加。 */
  refreshedAt: number | null
  refreshError: string
  /** 重置卡（张数、最早到期，v3-credits）和 API key 号的账户余额（v4-billing）。没有时不写。 */
  credits?: { cards: number; expiresAt: number | null; balance: number | null; currency?: string }
  /** 订阅到期时刻（v4-cards）。没有时不写。 */
  subscriptionUntil?: number
  /** 订阅套餐的显示名（v4-plans）。没有时不写。 */
  plan?: string
}

/** Google 号的模型（拉清单时顺路读到每个模型的额度）。 */
const agModels = ["gemini-4-neon-high", "gemini-4-neon-low", "gemini-4-carbon-high", "gemini-3.8-flash-high", "claude-opus-5-5-high", "claude-sonnet-5-5-medium"]

/**
 * 号的额度：Google 号照查额度的回复按组分（Gemini Models、Claude and GPT models，各 5 小时、每周），再加每个模型的
 * （窗口长度 0）；别的号是整个号的两个窗口。base 是两个窗口（5 小时、每周），不多取随机数（别的模拟数据不变）。
 */
function usageFor(plugin: string, base: MockAccount["usage"]): MockAccount["usage"] {
  if (plugin !== "google") return base
  const [five, week] = base
  const claude = [{ ...five, scope: "Claude and GPT models", percent: Math.round(five.percent / 3) }, { ...week, scope: "Claude and GPT models", percent: Math.round(week.percent / 4) }]
  const gemini = [{ ...five, scope: "Gemini Models" }, { ...week, scope: "Gemini Models" }]
  const models = agModels.map((m) => ({ scope: m, minutes: 0, percent: m.startsWith("gemini") ? five.percent : claude[0].percent, resetAt: five.resetAt }))
  return [...claude, ...gemini, ...models]
}

function account(id: string, plugin: string, auth: C.AuthKind, opts: Partial<MockAccount> = {}): MockAccount {
  const oauth = auth === "oauth"
  const name = id.replace(/\d+$/, "")
  return {
    id, plugin, auth, enabled: true,
    createdAt: now0 - (20 + Math.floor(rand() * 60)) * DAY,
    credentialState: "ok",
    expiresAt: oauth ? now0 + Math.floor((0.5 + rand() * 9) * DAY) : null,
    cooldown: null,
    usage: oauth ? usageFor(plugin, [
      { minutes: 300, percent: Math.round(rand() * 70), resetAt: now0 + Math.floor((0.2 + rand() * 4.6) * HOUR) },
      { minutes: 10080, percent: Math.round(10 + rand() * 60), resetAt: now0 + Math.floor((0.5 + rand() * 6) * DAY) },
    ]) : [],
    email: oauth ? `${name}-${id.slice(-2)}@team.example.com` : "",
    keyHint: oauth ? "" : `sk-…${id.slice(-2)}7f`,
    disabledReason: opts.enabled === false ? "人工停用" : "",
    maxConcurrency: oauth ? 3 : 0,
    modelsError: "", fetchedAt: now0 - Math.floor(rand() * 5 * HOUR),
    refreshedAt: oauth ? now0 - Math.floor(rand() * 8 * HOUR) : null, refreshError: "",
    ...opts,
  }
}

/** 号的平台（模拟：退役的 compatible 上的号按名字认，km 是 Kimi、zp 是智谱；别的插件只有一个平台）。 */
export function platformOfMock(a: Pick<MockAccount, "id" | "plugin">) {
  if (a.plugin === "compatible") return a.id.startsWith("km") ? "kimi" : "zhipu"
  return pluginDefs.find((u) => u.name === a.plugin)?.platforms[0]?.name ?? ""
}

export const accounts: MockAccount[] = [
  account("cx01", "openai", "oauth", { plan: "Pro 20x", credits: { cards: 1, expiresAt: now0 + 5 * DAY, balance: null }, subscriptionUntil: now0 + 18 * DAY + 5 * HOUR }),
  account("cx02", "openai", "oauth", { plan: "Plus", cooldown: { until: now0 + 52 * MIN, reason: "window_exhausted", rule: "openai.429-usage-limit" },
    usage: [{ minutes: 300, percent: 100, resetAt: now0 + 52 * MIN }, { minutes: 10080, percent: 88, resetAt: now0 + 2 * DAY + 3 * HOUR }] }),
  account("cx03", "openai", "oauth", { credentialState: "relogin", usage: [], modelsError: "令牌已失效，需要重新授权", refreshError: "授权已撤销" }),
  account("cx04", "openai", "oauth", { plan: "Team", subscriptionUntil: now0 + 2 * DAY + 13 * HOUR, usage: [{ minutes: 300, percent: 78, resetAt: now0 + 2.5 * HOUR }, { minutes: 10080, percent: 52, resetAt: now0 + 3.7 * DAY }] }),
  account("cx05", "openai", "oauth", { plan: "Pro 5x", maxConcurrency: 1, subscriptionUntil: now0 - DAY }),
  account("cx06", "openai", "oauth", { enabled: false, subscriptionUntil: now0 + 5 * DAY + 2 * HOUR }), // 7 天内标黄（v4-billing）
  // 只查到每周、没有 5 小时窗口（卡片上 5 小时一行条是空的、写 —）。
  account("cl01", "anthropic", "oauth", { plan: "Max 20x", credits: { cards: 4, expiresAt: now0 + 3 * DAY + 14 * HOUR + 30 * MIN, balance: null }, usage: [{ minutes: 10080, percent: 43, resetAt: now0 + 2 * DAY + 13 * HOUR + 20 * MIN }] }),
  account("cl02", "anthropic", "oauth", { plan: "Team 6.25x", usage: [{ minutes: 300, percent: 91, resetAt: now0 + 1.4 * HOUR }, { minutes: 10080, percent: 47, resetAt: now0 + 4.2 * DAY }] }),
  account("an01", "anthropic", "apikey", { maxConcurrency: 8 }),
  account("an02", "anthropic", "apikey", { cooldown: { until: now0 + 6 * MIN, reason: "rate_limited", rule: "anthropic.429" } }),
  account("an03", "anthropic", "apikey", { enabled: false, disabledReason: "disable: TOS_VIOLATION" }),
  account("ag01", "google", "oauth", { plan: "Ultra" }),
  account("ag02", "google", "oauth", { plan: "Pro", refreshError: "连接刷新地址失败", usage: usageFor("google", [{ minutes: 300, percent: 93, resetAt: now0 + 1.2 * HOUR }, { minutes: 10080, percent: 61, resetAt: now0 + 4 * DAY }]) }),
  account("ag03", "google", "oauth", { credentialState: "needs_human", refreshError: "原因未知" }),
  // API key 号的账户余额（v4-billing）：余额够、偏低（黄）、不足（红）、没查过。
  account("ds01", "deepseek", "apikey", { maxConcurrency: 20, credits: { cards: 0, expiresAt: null, balance: 23.5, currency: "CNY" } }),
  account("ds02", "deepseek", "apikey", { enabled: false }),
  account("ds04", "deepseek", "apikey", { maxConcurrency: 10, credits: { cards: 0, expiresAt: null, balance: 6.42, currency: "CNY" } }),
  account("ds05", "deepseek", "apikey", { credits: { cards: 0, expiresAt: null, balance: 0.31, currency: "USD" } }),
  account("ds03", "deepseek", "apikey", {}),
  // 退役的 compatible 上别的平台的号（v5-deepseek 迁移）：停用，原因“暂无插件”。
  account("km01", "compatible", "apikey", { enabled: false, disabledReason: "暂无插件" }),
  account("zp01", "compatible", "apikey", { enabled: false, disabledReason: "暂无插件" }),
]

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
  plugin: string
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
  "carol-laptop": [["claude-sonnet-4-5", 4], ["gemini-3-flash", 2]],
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

/** 模型在哪个插件：claude-sonnet-4-5 两边都有，多数走 anthropic。 */
function pluginOf(model: string) {
  if (model === "claude-sonnet-4-5") return rand() < 0.75 ? "anthropic" : "google"
  return pluginDefs.find((u) => u.models.some((x) => x.slug === model))!.name
}

/** 一天里各小时（北京时间）的忙闲。 */
const hourCurve = [0.15, 0.1, 0.08, 0.06, 0.06, 0.08, 0.15, 0.3, 0.6, 0.9, 1, 1, 0.85, 0.9, 1, 1, 0.95, 0.85, 0.7, 0.6, 0.55, 0.5, 0.4, 0.25]

/** 有过故障的时段：插件、开始、结束、失败率。 */
const incidents = [
  { plugin: "google", from: now0 - 12 * DAY - 5 * HOUR, to: now0 - 12 * DAY + 2 * HOUR, fail: 0.45 },
  { plugin: "openai", from: now0 - 4 * DAY - 2 * HOUR, to: now0 - 4 * DAY - HOUR, fail: 0.25 },
  { plugin: "deepseek", from: now0 - 2 * DAY - 3 * HOUR, to: now0 - 2 * DAY, fail: 0.07 },
  { plugin: "anthropic", from: now0 - 22 * DAY, to: now0 - 21.6 * DAY, fail: 0.12 },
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
  const plugin = pluginOf(sent)
  // 客户端写的模型名：一部分 key 写别名（gpt-6.1 由规则改成 gpt-6.1-sol）；Google 上的 Claude 实际发 -thinking 版。
  const model = sent === "gpt-6.1-sol" && rand() < 0.3 ? "gpt-6.1" : sent
  const upstreamModel = plugin === "google" && sent.startsWith("claude") ? `${sent}-thinking` : sent
  const pool = accounts.filter((a) => a.plugin === plugin && a.enabled && a.credentialState === "ok")
  const chosen = pick(pool.length ? pool : accounts.filter((a) => a.plugin === plugin))
  const acct = chosen.id
  const inc = incidents.find((x) => x.plugin === plugin && at >= x.from && at < x.to)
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
  const thinking = sent.includes("reasoner") || sent.includes("thinking") || sent.includes("sol") || upstreamModel.endsWith("-thinking")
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
    key: k, user: owner, model, plugin, platform: platformOfMock(chosen), account: acct,
    attempts: outcome === "upstream_error" && rand() < 0.5 ? 2 : 1,
    status, outcome, errorCode, durationMs, firstTokenMs: outcome === "ok" && seq % 7 !== 0 ? ttft : null, tokens,
  }
}

export const requests: MockRequest[] = genRequests()

/** 30 天以前的每天每个插件的可用率（只给状态条用，按天的请求数和成功数）。 */
export const olderDays: Record<string, { ok: number; failed: number }[]> = Object.fromEntries(
  pluginDefs.map((u) => [u.name, Array.from({ length: 60 }, (_, i) => {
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
