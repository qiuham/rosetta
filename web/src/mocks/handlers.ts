/**
 * 模拟的管理接口：照 api/contract.ts 一个接口一个处理函数，在浏览器里拦截 /api/*。
 * `impl` 的类型要求 contract 里的每个接口都有实现：后端加一个接口，这里不补，类型检查就过不了。
 * 谁能调（公开、登录、管理员）和普通用户只看自己的，都照约定模拟。
 */
import { delay, http, HttpResponse, type HttpResponseResolver } from "msw"

import { endpoints, type EndpointKey } from "@/api/contract"
import type * as C from "@/api/contract"
import {
  accounts, bjDay, bjHour, DAY, HOUR, keys, MIN, newSecret, olderDays, requests, configState, session, stamp, pluginDefs, users, platformOfMock, platformCatalog,
  type MockAccount, type MockRequest,
} from "@/mocks/data"

const base = `${import.meta.env.BASE_URL}api`

// ───────────── 小工具 ─────────────

const json = <T,>(body: T, status = 200) => HttpResponse.json(body as never, { status })
const fail = (status: number, error: string) => HttpResponse.json({ error } satisfies C.ErrorBody, { status })
const noContent = () => new HttpResponse(null, { status: 204 })

type Ctx = { request: Request; params: Record<string, string | readonly string[] | undefined> }
type Impl = (c: Ctx & { me: { name: string; admin: boolean } | null; url: URL }) => Response | Promise<Response>

function param(c: Ctx, name: string) {
  const v = c.params[name]
  return decodeURIComponent(Array.isArray(v) ? v[0] : (v as string))
}

async function body<T>(c: Ctx): Promise<T | null> {
  try {
    return (await c.request.json()) as T
  } catch {
    return null
  }
}

function currentUser() {
  const name = session.get()
  const u = name ? users.find((x) => x.name === name) : undefined
  return u && u.enabled ? { name: u.name, admin: u.admin } : null
}

const emptyOutcomes = (): Record<C.Outcome, number> => ({ ok: 0, upstream_error: 0, no_account: 0, quota: 0, client_error: 0, client_gone: 0 })

/** 4 个 token 数写成 contract 的 Tokens：合计、命中率 = 读 ÷（未缓存 + 读 + 写），没有输入时 null。 */
function tokensBody(t: NonNullable<MockRequest["tokens"]>): C.Tokens {
  const prompt = t.input + t.cacheRead + t.cacheWrite
  return {
    input: t.input, cache_read: t.cacheRead, cache_write: t.cacheWrite, output: t.output,
    total: prompt + t.output, hit_rate: prompt ? t.cacheRead / prompt : null,
  }
}

/** 一批请求的 token 合计；拿不到用量的请求不算。 */
function sumTokens(rs: readonly MockRequest[]): C.Tokens {
  const t = { input: 0, cacheRead: 0, cacheWrite: 0, output: 0 }
  for (const r of rs) {
    if (!r.tokens) continue
    t.input += r.tokens.input
    t.cacheRead += r.tokens.cacheRead
    t.cacheWrite += r.tokens.cacheWrite
    t.output += r.tokens.output
  }
  return tokensBody(t)
}

/** 一组毫秒值的分位（线性插值，四舍五入），分位和 samples 对齐后端。 */
function latencyOf(vals: readonly number[]): C.LatencyStats {
  const xs = vals.filter((v) => Number.isFinite(v)).sort((a, b) => a - b)
  if (!xs.length) return { avg: null, p50: null, p95: null, samples: 0 }
  const q = (p: number) => {
    const pos = p * (xs.length - 1)
    const lo = Math.floor(pos), hi = Math.ceil(pos)
    return Math.round(lo === hi ? xs[lo] : xs[lo] + (pos - lo) * (xs[hi] - xs[lo]))
  }
  return { avg: xs.reduce((n, v) => n + v, 0) / xs.length, p50: q(0.5), p95: q(0.95), samples: xs.length }
}

/** 一批成功请求的性能（不含失败、测试连接和本地数 token；mock 里没有后两样）。 */
export function performanceOf(rs: readonly MockRequest[]): C.Performance {
  const ok = rs.filter((r) => r.outcome === "ok")
  let output = 0, ms = 0
  for (const r of ok) {
    if (r.tokens && r.tokens.output >= 2 && r.firstTokenMs != null && r.durationMs - r.firstTokenMs >= 50) {
      output += r.tokens.output
      ms += r.durationMs - r.firstTokenMs
    }
  }
  return {
    ttft_ms: latencyOf(ok.map((r) => r.firstTokenMs).filter((v): v is number => v != null)),
    duration_ms: latencyOf(ok.map((r) => r.durationMs)),
    avg_tps: ms > 0 && output > 0 ? output * 1000 / ms : null,
  }
}

/** 单行首字后输出速度：output_tokens × 1000 ÷（duration_ms - first_token_ms）。 */
function tpsOf(r: MockRequest) {
  return r.outcome === "ok" && r.tokens && r.tokens.output >= 2 && r.firstTokenMs != null && r.durationMs - r.firstTokenMs >= 50
    ? r.tokens.output * 1000 / (r.durationMs - r.firstTokenMs) : null
}

/** 一批请求的计数，口径照 contract 的 Outcome。 */
export function counts(rs: readonly MockRequest[]): C.Counts {
  const c: C.Counts = { requests: 0, outcomes: emptyOutcomes(), success_rate: null, tokens: sumTokens(rs) }
  for (const r of rs) {
    c.requests++
    c.outcomes[r.outcome]++
  }
  const counted = c.outcomes.ok + c.outcomes.upstream_error + c.outcomes.no_account
  c.success_rate = counted ? c.outcomes.ok / counted : null
  return c
}

/** 时间范围：[from, to)。 */
function rangeBounds(range: C.Range, now = Date.now()): [number, number] {
  if (range === "today") return [bjDay(now), now + 1]
  const days = range === "7d" ? 7 : 30
  return [bjDay(now) - (days - 1) * DAY, now + 1]
}

function between(from: number, to: number) {
  return requests.filter((r) => r.at >= from && r.at < to)
}

function accountProblem(a: MockAccount, now: number) {
  if (!a.enabled) return false
  if (a.credentialState !== "ok") return true
  if (a.cooldown && a.cooldown.until > now) return true
  const last = requests.filter((r) => r.account === a.id && r.at >= now - HOUR)
  const bad = last.filter((r) => r.outcome === "upstream_error").length
  return last.length > 0 && bad * 2 > last.length
}

/** 启用（同服务端 store.EnableAccount：清停用原因、撤冷却）或暂停（人工停用）。 */
function setEnabled(a: MockAccount, on: boolean) {
  a.enabled = on
  a.disabledReason = on ? "" : "人工停用"
  if (on) a.cooldown = null
}

/** 号的设置（模拟数据只在内存里记，按号）：备注、代理、号的设置这些。 */
const settings = new Map<string, C.AccountSettings>()

/** 号的设置文本解成 JSON（模拟只认 JSON；服务端 YAML 也认）。 */
function parseSettings(text: string | undefined): Record<string, unknown> | null {
  if (!text?.trim()) return null
  try {
    const v: unknown = JSON.parse(text)
    return v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : null
  } catch {
    return null
  }
}

/** 模拟刷新令牌：凭据正常就换一个 8 小时后过期的；要重新登录的号失败。 */
function refreshMock(a: MockAccount): C.RefreshResult {
  if (!a.enabled && a.disabledReason !== "人工停用" || a.auth !== "oauth") return { ok: false, error: "账号被上游停用，或不是 OAuth 账号" }
  if (a.credentialState !== "ok") return { ok: false, error: "需要重新授权" }
  a.refreshedAt = Date.now()
  a.refreshError = ""
  a.expiresAt = Date.now() + 8 * 60 * 60_000
  return { ok: true }
}

function toAccount(a: MockAccount, now: number): C.Account {
  const s = settings.get(a.id) ?? {}
  const parsed = parseSettings(s.options)
  const overrides = [...Object.keys(parsed ?? {}), ...(s.base_url ? ["base_url"] : []), ...(s.headers && Object.keys(s.headers).length ? ["headers"] : []),
    ...(a.maxConcurrency ? ["max_concurrency"] : [])].sort()
  return {
    id: a.id, plugin: a.plugin, legacy: "", note: s.note ?? "", proxy: s.proxy ?? "", base_url: s.base_url ?? "",
    format: a.plugin === "deepseek" || a.plugin === "compatible" ? "claude" : "", platform: s.platform ?? platformOfMock(a), options: s.options ?? "", headers: s.headers ?? {},
    models_fetched_at: a.credentialState === "relogin" ? null : stamp(a.fetchedAt), models_error: a.modelsError, settings: parsed, overrides,
    auth: a.auth, enabled: a.enabled, paused: !a.enabled && a.disabledReason === "人工停用",
    disabled_reason: a.enabled || a.disabledReason === "人工停用" ? "" : a.disabledReason,
    created_at: stamp(a.createdAt), credential_state: a.credentialState, email: a.email, key_hint: a.keyHint, expires_at: stamp(a.expiresAt),
    subscription_until: stamp(a.subscriptionUntil ?? null),
    plan: a.plan ?? "", plan_at: a.plan ? stamp(a.fetchedAt) : null,
    refreshed_at: stamp(a.refreshedAt), refresh_error: a.refreshError,
    next_refresh_at: a.auth === "oauth" && (a.enabled || a.disabledReason === "人工停用") && a.credentialState === "ok" && a.expiresAt
      ? stamp(a.refreshError ? now + 5 * 60_000 : a.expiresAt - 5 * 60_000) : null,
    cooldown: a.cooldown && a.cooldown.until > now ? { until: stamp(a.cooldown.until), reason: a.cooldown.reason, rule: a.cooldown.rule } : null,
    usage: a.usage.map((u) => ({ scope: u.scope ?? "", window_minutes: u.minutes, used_percent: u.percent, reset_at: stamp(u.resetAt), seen_at: stamp(a.fetchedAt) })),
    credits: { cards: a.credits?.cards ?? 0, cards_expire_at: stamp(a.credits?.expiresAt ?? null), cards_at: a.credits?.cards ? stamp(a.fetchedAt) : null,
      balance: a.credits?.balance ?? null, balance_at: a.credits?.balance != null ? stamp(a.fetchedAt) : null, currency: a.credits?.currency ?? "" },
    balance_query: balanceQueryOf(a),
    models: a.credentialState === "relogin" ? 0 : (pluginDefs.find((u) => u.name === a.plugin)?.models.length ?? 0),
    max_concurrency: a.maxConcurrency,
    disable_cooling: s.disable_cooling === true,
  }
}

/** 模拟的余额查询（v4-billing）：DeepSeek、Kimi、OpenRouter 的 API key 号有，界线是默认的 10、0.5。 */
function balanceQueryOf(a: MockAccount): C.BalanceQuery | null {
  return a.auth === "apikey" && platformOfMock(a) === "deepseek" ? { warn_below: 10, low_below: 0.5 } : null
}

/** 模拟的客户端回复方式：序号逢 7 的一次回完，别的流式。 */
function transportOf(r: MockRequest): C.Transport {
  return r.seq % 7 === 0 ? "http" : "sse"
}

/** 模拟的上游连法：OpenAI 走 WebSocket，别的同客户端。 */
function upstreamOf(r: MockRequest): C.Transport {
  return r.platform === "openai" ? "ws" : transportOf(r)
}

/** 模拟的失败信息：上游出错的请求记空回复和收到的消息种类。 */
function failOf(r: MockRequest) {
  if (r.outcome !== "upstream_error") return { fail: "", events: "" }
  return upstreamOf(r) === "ws"
    ? { fail: "empty_body", events: "response.created response.in_progress response.output_item.added response.output_item.done response.completed" }
    : { fail: "empty_body", events: "message_start ping message_stop" }
}

/** 模拟的客户端：按平台猜（Anthropic 的是 Claude Code，OpenAI 的是 Codex，别的轮流是 Cursor、OpenCode、认不出）。 */
function harnessOf(r: MockRequest): string {
  if (r.platform === "anthropic") return "claude_code"
  if (r.platform === "openai") return "codex"
  return ["cursor", "opencode", ""][r.seq % 3]
}

/** 一行请求。普通用户看不到号池：account、platform 置空。 */
function toRequest(r: MockRequest, admin: boolean): C.RequestRow {
  return {
    harness: harnessOf(r),
    seq: r.seq, at: stamp(r.at), request_id: r.requestId, key: r.key, model: r.model,
    account: admin ? r.account : "", platform: admin ? r.platform : "",
    attempts: r.attempts, status: r.status, duration_ms: r.durationMs, first_token_ms: r.firstTokenMs, tps: tpsOf(r),
    user: r.user, outcome: r.outcome,
    tokens: r.tokens ? tokensBody(r.tokens) : null, test: false,
    transport: transportOf(r), upstream_transport: admin ? upstreamOf(r) : "", ...(admin ? failOf(r) : { fail: "", events: "" }),
  }
}

function toKey(k: (typeof keys)[number]): C.KeyItem {
  return {
    name: k.name, user: k.user, created_at: stamp(k.createdAt),
    masked: k.secret ? `${k.secret.slice(0, 7)}…${k.secret.slice(-4)}` : "",
  }
}

function toUser(u: (typeof users)[number], now: number): C.User {
  return {
    name: u.name, admin: u.admin, enabled: u.enabled, note: u.note, keys: keys.filter((k) => k.user === u.name).length,
    sessions: u.name === session.get() ? 1 : u.admin ? 1 : 0, locked_until: u.lockedUntil > now ? stamp(u.lockedUntil) : null,
    password_at: stamp(u.passwordAt), created_at: stamp(u.createdAt), can_login: u.password,
  }
}

/** 一个插件一天或一小时的可用性。 */
function slot(from: number, rs: readonly MockRequest[]): C.AvailabilitySlot {
  const c = counts(rs)
  const counted = c.outcomes.ok + c.outcomes.upstream_error + c.outcomes.no_account
  const rate = counted ? c.outcomes.ok / counted : null
  const errs = new Map<string, number>()
  for (const r of rs) if (r.outcome === "upstream_error" || r.outcome === "no_account") errs.set(String(r.status), (errs.get(String(r.status)) ?? 0) + 1)
  return {
    from: stamp(from), counted, ok: c.outcomes.ok, rate,
    level: rate === null ? "none" : rate >= 0.99 ? "ok" : rate >= 0.95 ? "degraded" : "down",
    quota: c.outcomes.quota, client_gone: c.outcomes.client_gone,
    top_errors: [...errs.entries()].sort((a, b) => b[1] - a[1]).slice(0, 3).map(([code, count]) => ({ code, count })),
  }
}

function availabilityRow(platform: string, span: "90d" | "24h", now: number, model?: string) {
  const rs = requests.filter((r) => r.platform === platform && (!model || r.model === model))
  const plugin = pluginDefs.find((u) => u.platforms.some((p) => p.name === platform))?.name ?? ""
  const slots: C.AvailabilitySlot[] = []
  if (span === "24h") {
    const first = bjHour(now) - 23 * HOUR
    for (let i = 0; i < 24; i++) slots.push(slot(first + i * HOUR, rs.filter((r) => r.at >= first + i * HOUR && r.at < first + (i + 1) * HOUR)))
  } else {
    const today = bjDay(now)
    for (let i = 89; i >= 0; i--) {
      const from = today - i * DAY
      if (i >= 30) {
        const d = olderDays[plugin][89 - i]
        const counted = model ? Math.round((d.ok + d.failed) / 3) : d.ok + d.failed
        const okN = model ? Math.round(d.ok / 3) : d.ok
        const rate = counted ? okN / counted : null
        slots.push({ from: stamp(from), counted, ok: okN, rate, level: rate === null ? "none" : rate >= 0.99 ? "ok" : rate >= 0.95 ? "degraded" : "down", quota: 0, client_gone: 0, top_errors: [] })
      } else slots.push(slot(from, rs.filter((r) => r.at >= from && r.at < from + DAY)))
    }
  }
  const okSum = slots.reduce((n, s) => n + s.ok, 0)
  const counted = slots.reduce((n, s) => n + s.counted, 0)
  return { slots, rate: counted ? okSum / counted : null }
}

/** 按 by 分组。 */
function groupBy(rs: readonly MockRequest[], by: C.StatsBy): Map<string, MockRequest[]> {
  const g = new Map<string, MockRequest[]>()
  for (const r of rs) {
    const k = by === "hour" ? String(bjHour(r.at)) : by === "day" ? String(bjDay(r.at)) : r[by]
    const list = g.get(k)
    if (list) list.push(r)
    else g.set(k, [r])
  }
  return g
}

// ───────────── 版本号和更新（模拟：现在 v0.1.5，最新 v0.1.6；更新后点重启才变） ─────────────

const sys = { version: "v0.1.5", install: "release" as C.Install, pending: "" }
const mockReleases: C.ReleaseInfo[] = ["v0.1.6", "v0.1.5", "v0.1.4", "v0.1.3", "v0.1.2"].map((v, i) => ({
  version: v, name: `rosetta ${v}`, published_at: stamp(Date.now() - i * 3 * DAY)!, url: `https://github.com/qiuham/rosetta/releases/tag/${v}`,
  notes: i === 0 ? "- 账号状态照 sub2api 分四种：正常、限流、错误、暂停\n- Antigravity 号卡片只显示 Gemini 组的 5h、7d 两行\n- 侧栏显示版本号，有新版本时提示，能一键更新" : `- ${v} 的改动`,
}))

// ───────────── 模型路由（模拟：内存里的规则） ─────────────

let routingRules: C.RoutingRule[] = []
let routingNextID = 1

function mockRoutingRules(): C.RoutingRules {
  return { rules: routingRules.map((r) => ({ ...r, targets: r.targets.map((t) => ({ ...t })) })) }
}

function mockRuleFrom(id: number, b: C.RoutingRuleInput, sort: number): C.RoutingRule {
  const seq: Record<number, number> = {}
  const targets = [...(b.targets ?? [])].sort((a, c) => a.tier - c.tier).map((t) => {
    const n = seq[t.tier] ?? 0
    seq[t.tier] = n + 1
    return { tier: t.tier, seq: n, type: t.type, target_id: t.target_id, weight: t.weight || 1 }
  })
  return { id, pattern: b.pattern.trim(), enabled: b.enabled, strategy: b.strategy || "round_robin", fallback_rest: b.fallback_rest,
    sort_order: sort, note: b.note ?? "", updated_at: stamp(Date.now()), targets }
}

function mockMatch(pattern: string, model: string): boolean {
  if (!/[*?[\\]/.test(pattern)) return pattern === model
  const re = new RegExp("^" + pattern.replace(/[.+^${}()|[\]\\]/g, "\\$&").replace(/\*/g, ".*").replace(/\?/g, ".") + "$")
  return re.test(model)
}

// ───────────── 每个接口 ─────────────

const adminOnly = new Set<string>(endpoints.filter((e) => e.who === "管理员").map((e) => `${e.method} ${e.path}`))
const loginOnly = new Set<string>(endpoints.filter((e) => e.who === "登录").map((e) => `${e.method} ${e.path}`))

const impl: Record<EndpointKey, Impl> = {
  "GET /setup": () => json<C.Setup>({ has_admin: users.some((u) => u.admin && u.enabled) }),
  "POST /login": async (c) => {
    const b = await body<C.LoginRequest>(c)
    const u = users.find((x) => x.name === b?.name?.trim())
    if (!u || !u.enabled || !u.password) return fail(401, "用户名或密码错误")
    session.set(u.name)
    return noContent()
  },
  "POST /logout": () => {
    session.set(null)
    return noContent()
  },
  "GET /whoami": (c) => json<C.Me>(c.me!),
  "PUT /me/password": async (c) => {
    const b = await body<C.ChangeMyPassword>(c)
    if (!b?.old_password) return fail(403, "当前密码错误")
    if (!b.password || b.password.length < 1) return fail(400, "请输入密码")
    session.set(null)
    return noContent()
  },

  "GET /overview": () => {
    const now = Date.now()
    const today = between(bjDay(now), now + 1)
    const first = bjHour(now) - 23 * HOUR
    return json<C.Overview>({
      accounts: accounts.length, enabled: accounts.filter((a) => a.enabled).length,
      cooling: accounts.filter((a) => a.cooldown && a.cooldown.until > now).length,
      today: { from: stamp(bjDay(now)), total: today.length, failed: today.filter((r) => r.status < 200 || r.status >= 300).length },
      hourly: Array.from({ length: 24 }, (_, i) => {
        const rs = between(first + i * HOUR, first + (i + 1) * HOUR)
        return { from: stamp(first + i * HOUR), total: rs.length, failed: rs.filter((r) => r.status < 200 || r.status >= 300).length }
      }),
    })
  },
  "GET /dashboard": ({ url }) => {
    const range = (url.searchParams.get("range") ?? "today") as C.Range
    if (!["today", "7d", "30d"].includes(range)) return fail(400, "range 要写 today、7d 或 30d")
    const now = Date.now()
    const [from, to] = rangeBounds(range, now)
    const rs = between(from, to)
    const step = range === "today" ? HOUR : DAY
    const n = range === "today" ? 24 : range === "7d" ? 7 : 30
    const lastHour = between(now - HOUR, now + 1)
    const lh = counts(lastHour)
    return json<C.Dashboard>({
      range, from: stamp(from), to: stamp(now),
      accounts: { total: accounts.length, enabled: accounts.filter((a) => a.enabled).length, problem: accounts.filter((a) => accountProblem(a, now)).length },
      counts: counts(rs), previous: counts(between(from - (to - from), from)),
      models: { listed: new Set(pluginDefs.flatMap((u) => u.models.map((x) => x.slug))).size, used: new Set(rs.map((r) => r.model)).size },
      performance: performanceOf(rs),
      traffic: { requests_per_min: lh.requests / 60, tokens_per_min: lh.tokens.total / 60 },
      series: Array.from({ length: n }, (_, i) => {
        const f = from + i * step
        const list = between(f, f + step)
        return { from: stamp(f), counts: counts(list), performance: performanceOf(list) }
      }),
    })
  },
  "GET /stats": ({ url, me }) => {
    const p = url.searchParams
    const by = (p.get("by") ?? "model") as C.StatsBy
    if (!me!.admin && ["user", "account", "platform"].includes(by)) return fail(403, "普通用户只能按 key、model、hour、day 看自己的")
    const now = Date.now()
    const [from, to] = p.get("range") ? rangeBounds(p.get("range") as C.Range, now) : [Date.parse(p.get("from") ?? "") || bjDay(now), Date.parse(p.get("to") ?? "") || now + 1]
    let rs = between(from, to)
    for (const f of ["platform", "model", "account", "user", "key"] as const) {
      const v = p.get(f)
      if (v) rs = rs.filter((r) => r[f] === v)
    }
    if (!me!.admin) rs = rs.filter((r) => r.user === me!.name)
    const limit = Number(p.get("limit") ?? 100)
    const withMetrics = p.get("metrics") === "1"
    let rows: C.Stats["rows"] = [...groupBy(rs, by).entries()].map(([k, list]) => ({
      key: by === "hour" || by === "day" ? stamp(Number(k))! : k, counts: counts(list), last_used_at: stamp(list[list.length - 1].at),
      ...(withMetrics ? { performance: performanceOf(list) } : {}),
    }))
    let others: C.Counts | null = null
    if (by === "hour" || by === "day") rows.sort((a, b) => a.key.localeCompare(b.key))
    else {
      rows.sort((a, b) => b.counts.requests - a.counts.requests)
      if (rows.length > limit) {
        const rest = new Set(rows.slice(limit).map((r) => r.key))
        others = counts(rs.filter((r) => rest.has(r[by])))
        rows = rows.slice(0, limit)
      }
    }
    return json<C.Stats>({ by, from: stamp(from), to: stamp(now), rows, others, total: counts(rs),
      ...(withMetrics ? { performance: performanceOf(rs) } : {}) })
  },
  "GET /availability": ({ url }) => {
    const span = url.searchParams.get("span") === "24h" ? "24h" : "90d"
    const only = url.searchParams.get("platform")
    const now = Date.now()
    if (url.searchParams.get("by") === "account") {
      const first = bjHour(now) - 23 * HOUR
      return json<C.Availability>({
        span: "24h", rows: [],
        accounts: accounts.map((a) => {
          const rs = requests.filter((r) => r.account === a.id)
          const slots = Array.from({ length: 24 }, (_, i) => slot(first + i * HOUR, rs.filter((r) => r.at >= first + i * HOUR && r.at < first + (i + 1) * HOUR)))
          const ok = slots.reduce((n, x) => n + x.ok, 0)
          const counted = slots.reduce((n, x) => n + x.counted, 0)
          return { account: a.id, rate: counted ? ok / counted : null, ok, failed: counted - ok, slots }
        }),
      })
    }
    const used = new Set([...accounts.map(platformOfMock), ...requests.map((r) => r.platform)])
    return json<C.Availability>({
      span,
      rows: pluginDefs.flatMap((u) => u.platforms.map((p) => p.name)).filter((p) => only ? p === only : used.has(p)).map((p) => ({
        platform: p, ...availabilityRow(p, span, now),
        models: only ? [...new Set(requests.filter((r) => r.platform === p).map((r) => r.model))].sort()
          .map((model) => ({ model, ...availabilityRow(p, span, now, model) })) : undefined,
      })),
    })
  },

  "GET /accounts": () => {
    const now = Date.now()
    return json<C.Accounts>({ accounts: accounts.map((a) => toAccount(a, now)) })
  },
  "POST /accounts": async (c) => {
    const b = await body<C.ImportAccount>(c)
    if (!b?.plugin || !b.credentials) return fail(400, "请填写 plugin 和 credentials")
    if (!/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(b.id)) return fail(400, `添加账号 ${b.id} 失败：名称 "${b.id}" 须以字母或数字开头，只能包含字母、数字、_ . -`)
    const up = pluginDefs.find((u) => u.name === b.plugin)
    if (!up) return fail(400, `添加账号 ${b.id} 失败：插件 "${b.plugin}" 不在本程序里`)
    let cred: Record<string, string>
    try {
      cred = JSON.parse(b.credentials) as Record<string, string>
    } catch {
      return fail(400, "凭证有误：第 1 行不是合法的 JSON")
    }
    const auth: C.AuthKind = cred.api_key ? "apikey" : "oauth"
    if (auth === "oauth" && (!cred.access_token || !cred.refresh_token)) return fail(400, "凭证有误：缺 refresh_token")
    if (!up.auths.includes(auth)) return fail(400, `插件 ${b.plugin} 不支持 ${auth} 账号`)
    if (accounts.some((a) => a.id === b.id)) return fail(409, `添加账号 ${b.id} 失败：已存在`)
    accounts.push({ ...accounts[0], id: b.id, plugin: b.plugin, auth, createdAt: Date.now(), cooldown: null, disabledReason: "",
      email: cred.email ?? "", expiresAt: auth === "oauth" ? Date.now() + 9 * DAY : null, usage: [], credits: undefined, credentialState: "ok", enabled: true })
    return json({ id: b.id }, 201)
  },
  "PATCH /accounts/{id}": async (c) => {
    const a = accounts.find((x) => x.id === param(c, "id"))
    if (!a) return fail(404, "账号不存在")
    const b = (await body<C.AccountUpdate>(c)) ?? {}
    if (b.max_concurrency !== undefined && b.max_concurrency < 0) return fail(400, "max_concurrency 不能是负数")
    if (b.enabled !== undefined) setEnabled(a, b.enabled)
    if (b.max_concurrency !== undefined) a.maxConcurrency = b.max_concurrency
    const { enabled: _e, max_concurrency: _m, ...rest } = b
    settings.set(a.id, { ...settings.get(a.id), ...rest })
    return noContent()
  },
  "DELETE /accounts/{id}": (c) => {
    const i = accounts.findIndex((x) => x.id === param(c, "id"))
    if (i < 0) return fail(404, "账号不存在")
    accounts.splice(i, 1)
    return noContent()
  },
  "POST /accounts/batch": async (c) => {
    const b = await body<C.AccountBatch>(c)
    if (!b || !["enable", "disable", "delete", "proxy", "refresh"].includes(b.action)) return fail(400, `action 要写 enable、disable、delete、proxy 或 refresh，不能写 "${b?.action ?? ""}"`)
    const ids = [...new Set(b.ids ?? [])].filter(Boolean)
    if (!ids.length) return fail(400, "请至少选择一个账号")
    const results: C.AccountBatchResult["results"] = ids.map((id) => {
      const i = accounts.findIndex((a) => a.id === id)
      if (i < 0) return { id, ok: false, error: "账号不存在" }
      if (b.action === "refresh") {
        const r = refreshMock(accounts[i])
        return r.ok ? { id, ok: true } : { id, ok: false, error: r.error }
      }
      if (b.action === "delete") accounts.splice(i, 1)
      else if (b.action === "proxy") {
        if (b.proxy && !/^(https?|socks5h?):\/\/./.test(b.proxy)) return { id, ok: false, error: `代理 "${b.proxy}" 写法不对` }
        settings.set(id, { ...settings.get(id), proxy: b.proxy })
      } else setEnabled(accounts[i], b.action === "enable")
      return { id, ok: true }
    })
    await delay(150)
    return json<C.AccountBatchResult>({ results })
  },
  "POST /accounts/{id}/refresh": async (c) => {
    const a = accounts.find((x) => x.id === param(c, "id"))
    if (!a) return fail(404, "账号不存在")
    if (!a.enabled || a.auth !== "oauth") return fail(400, "账号不支持刷新令牌：账号已停用或不是 OAuth 账号")
    await delay(300)
    return json<C.RefreshResult>(refreshMock(a))
  },
  "POST /accounts/check": async (c) => {
    const b = (await body<C.AccountCheck>(c)) ?? { id: "" }
    const problems: C.Problem[] = []
    if (b.plugin) {
      if (!/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(b.id)) problems.push({ field: "id", message: `名称 "${b.id}" 须以字母或数字开头，只能包含字母、数字、_ . -` })
      else if (accounts.some((a) => a.id === b.id)) problems.push({ field: "id", message: `名称 ${b.id} 已存在` })
      const p = pluginDefs.find((u) => u.name === b.plugin)
      if (!p) problems.push({ field: "plugin", message: `不认识的插件 ${b.plugin}` })
      else {
        const auth = b.auth ?? "oauth"
        if (!p.auths.includes(auth)) problems.push({ field: "plugin", message: `插件 ${p.title} 不支持 ${auth} 账号` })
        if (p.platforms.length > 1 && !b.platform) problems.push({ field: "platform", message: "请选择平台" })
        if (p.formats.length > 0 && !b.format) problems.push({ field: "format", message: "请选择接口格式" })
        const fmt = b.format || p.formats[0] || ""
        const defaultBase = p.base_urls[fmt] || Object.values(p.base_urls)[0] || ""
        if (!b.base_url?.trim() && !defaultBase) problems.push({ field: "base_url", message: "请填写地址" })
      }
    } else if (!accounts.some((a) => a.id === b.id)) return fail(404, `检查账号 ${b.id} 失败：账号 ${b.id} 不存在`)
    if (b.proxy && !/^(https?|socks5h?):\/\/./.test(b.proxy)) problems.push({ field: "proxy", message: `代理 "${b.proxy}" 写法不对：要写 http://主机:端口、https://…、socks5://… 或 socks5h://…` })
    const options = parseSettings(b.options)
    if (b.options?.trim() && !options) problems.push({ field: "options", message: "插件设置：模拟数据只支持 JSON" })
    await delay(100)
    return json<C.CheckResult>({ ok: problems.length === 0, problems })
  },
  "POST /accounts/import/preview": async (c) => {
    const b = await body<C.ImportBody>(c)
    if (!b?.sources?.length) return fail(400, "要传至少一个文件或一段 JSON")
    await delay(150)
    return json<C.ImportRows>({ rows: mockImport(b, false) })
  },
  "POST /accounts/import": async (c) => {
    const b = await body<C.ImportBody>(c)
    if (!b?.sources?.length) return fail(400, "要传至少一个文件或一段 JSON")
    await delay(200)
    return json<C.ImportRows>({ rows: mockImport(b, true) })
  },
  "POST /accounts/{id}/sync": async (c) => {
    const a = accounts.find((x) => x.id === param(c, "id"))
    if (!a) return fail(404, `账号 ${param(c, "id")} 不可用`)
    await delay(400)
    a.fetchedAt = Date.now()
    return json<C.AccountModels>({ account: a.id, fetched_at: stamp(a.fetchedAt), error: a.modelsError, models: (pluginDefs.find((u) => u.name === a.plugin)?.models ?? []) })
  },
  "GET /suggested-map": ({ url }) => {
    const plugin = url.searchParams.get("plugin") ?? ""
    if (!plugin) return fail(400, "要写 plugin")
    const account = url.searchParams.get("account") ?? ""
    const map: Record<string, string> = plugin === "google" ? { "claude-opus-5-5": "claude-opus-5-5-high", "claude-haiku-*": "claude-sonnet-5-5-high" } : {}
    return json<C.SuggestedMap>({ plugin, account, source: Object.keys(map).length ? (account ? "models" : "default") : "none", models: account ? 3 : 0, map })
  },
  "GET /accounts/{id}/models": (c) => {
    const a = accounts.find((x) => x.id === param(c, "id"))
    if (!a) return fail(404, `账号 ${param(c, "id")} 不存在`)
    const relogin = a.credentialState === "relogin"
    return json<C.AccountModels>({
      account: a.id, fetched_at: relogin ? null : stamp(a.fetchedAt), error: a.modelsError,
      models: relogin ? [] : (pluginDefs.find((u) => u.name === a.plugin)?.models ?? []),
    })
  },
  "POST /accounts/{id}/probe": async (c) => {
    const a = accounts.find((x) => x.id === param(c, "id"))
    if (a && balanceQueryOf(a)) {
      // 模拟查余额：没查过的号查到 ¥ 18.00（DeepSeek）
      await delay(600)
      const cur = a.credits?.currency || (platformOfMock(a) === "openrouter" ? "USD" : "CNY")
      const bal = a.credits?.balance ?? 18
      a.credits = { cards: 0, expiresAt: null, balance: bal, currency: cur }
      a.fetchedAt = Date.now()
      return json<C.ProbeResult>({ status: 200, usage: [], last_probe_at: null, balance: bal, currency: cur })
    }
    if (!a || a.auth !== "oauth" || !["anthropic", "openai", "google"].includes(a.plugin)) return fail(400, "不支持查询额度")
    await delay(600)
    return json<C.ProbeResult>({ status: 200, usage: a.usage.filter((u) => u.minutes > 0)
      .map((u) => ({ scope: u.scope ?? "", minutes: u.minutes, used_percent: u.percent, reset_at: stamp(u.resetAt) })), last_probe_at: stamp(Date.now()) })
  },
  "POST /accounts/{id}/use-card": async (c) => {
    // 模拟：cl01 第一次已重置，之后没撞额度；cx01 这张卡已用过；没卡的号回 400
    const a = accounts.find((x) => x.id === param(c, "id"))
    if (!a || !a.credits?.cards) return fail(400, `没有能用的重置卡：账号 ${param(c, "id")} 没有能用的重置卡（先查询额度）`)
    await delay(500)
    if (a.plugin === "openai") return json<C.CardResult>({ result: "already_used", unknown: false })
    const first = a.credits.cards === 2
    a.credits = { ...a.credits, cards: first ? 1 : a.credits.cards }
    return json<C.CardResult>({ result: first ? "reset" : "not_limited", unknown: false })
  },
  "POST /accounts/{id}/test": async (c) => {
    const a = accounts.find((x) => x.id === param(c, "id"))
    if (!a) return fail(404, `账号 ${param(c, "id")} 不存在`)
    if (!a.enabled) return fail(400, `账号不可测试：账号 ${a.id} 不可用`)
    const b = await body<C.TestRequest>(c)
    const model = b?.model || (pluginDefs.find((u) => u.name === a.plugin)?.models ?? [])[0]?.slug || ""
    await delay(400 + Math.floor(Math.random() * 800))
    const base = { model, first_ms: null, total_ms: 300, reply: "", tokens: null, request_id: Math.random().toString(16).slice(2, 18) }
    if (a.credentialState === "relogin") {
      return json<C.TestResult>({ ...base, ok: false, status: 401, error: "OAuth token has expired", action: "冷却中 · 11-26 14:20 恢复，约 30 分钟" })
    }
    if (a.cooldown && a.cooldown.until > Date.now()) {
      return json<C.TestResult>({ ...base, ok: false, status: 429, error: "The usage limit has been reached", action: "冷却中 · 11-26 18:00 恢复，约 3 小时 40 分钟" })
    }
    return json<C.TestResult>({ ...base, ok: true, status: 200, first_ms: 820, total_ms: 1130, reply: "Hi! How can I help?", action: "", error: "",
      tokens: { input: 8, cache_read: 0, cache_write: 0, output: 5, total: 13, hit_rate: 0 } })
  },
  "POST /oauth/start": async (c) => {
    const b = await body<C.OAuthStart>(c)
    if (!b?.account) return fail(400, "请输入名称")
    if (b.plugin && accounts.some((a) => a.id === b.account)) return fail(409, `账号 ${b.account} 已存在`)
    const state = Math.random().toString(36).slice(2) + Math.random().toString(36).slice(2)
    const plugin = b.plugin ?? accounts.find((a) => a.id === b.account)?.plugin ?? "openai"
    if (!pluginDefs.find((u) => u.name === plugin)?.auths.includes("oauth")) return fail(400, `插件 ${plugin} 不支持 oauth 账号`)
    oauthPending.set(state, { plugin, account: b.account, relogin: !b.plugin })
    const hosts: Record<string, string> = { claude: "https://claude.ai/oauth/authorize", codex: "https://auth.openai.com/oauth/authorize", antigravity: "https://accounts.google.com/o/oauth2/v2/auth" }
    const host = hosts[plugin]
    return json<C.OAuthStarted>({ url: `${host}?client_id=mock&state=${state}&code_challenge=mock`, state, expires_at: stamp(Date.now() + 10 * MIN) })
  },
  "POST /oauth/finish": async (c) => {
    const b = await body<C.OAuthFinish>(c)
    const q = new URLSearchParams((b?.callback ?? "").replace(/^[^?]*\?/, ""))
    if (q.get("error")) return fail(400, q.get("error_description") ?? q.get("error")!)
    const pending = oauthPending.get(q.get("state") ?? "")
    if (!q.get("code") || !q.get("state")) return fail(400, "回调 URL 缺少 code 或 state")
    if (!pending) return fail(410, "授权已过期或已完成，请重新开始")
    oauthPending.delete(q.get("state")!)
    const email = `${pending.account}@team.example.com`
    if (pending.relogin) {
      const a = accounts.find((x) => x.id === pending.account)
      if (a) a.credentialState = "ok"
      return json<C.OAuthFinished>({ account: pending.account, email, plan: "plus" })
    }
    accounts.push({ ...accounts[0], id: pending.account, plugin: pending.plugin, auth: "oauth", createdAt: Date.now(), cooldown: null, disabledReason: "", email, usage: [], credits: undefined, credentialState: "ok", enabled: true })
    return json<C.OAuthFinished>({ account: pending.account, email, plan: "plus" }, 201)
  },

  "GET /requests": ({ url, me }) => {
    const p = url.searchParams
    const admin = me!.admin
    let rs = requests as readonly MockRequest[]
    const from = Date.parse(p.get("from") ?? "")
    const to = Date.parse(p.get("to") ?? "")
    if (from) rs = rs.filter((r) => r.at >= from)
    if (to) rs = rs.filter((r) => r.at < to)
    for (const f of ["key", "account", "user", "platform", "outcome"] as const) {
      const v = p.get(f)
      if (v && (admin || !["account", "user", "platform"].includes(f))) rs = rs.filter((r) => r[f] === v)
    }
    const model = p.get("model")
    if (model) rs = rs.filter((r) => r.model === model)
    if (p.get("status")) rs = rs.filter((r) => r.status === Number(p.get("status")))
    if (p.get("transport")) rs = rs.filter((r) => transportOf(r) === p.get("transport"))
    if (!admin) rs = rs.filter((r) => r.user === me!.name)
    const sorted = [...rs].sort((a, b) => b.at - a.at || b.seq - a.seq)
    const offset = Number(p.get("cursor") ?? 0)
    const limit = Math.min(Number(p.get("limit") ?? 50), 200)
    const page = sorted.slice(offset, offset + limit)
    const c = counts(rs)
    const summary: C.RequestSummary = p.get("summary") === "0" ? {
      requests: 0, success_rate: null, avg_duration_ms: null,
      performance: {
        ttft_ms: { avg: null, p50: null, p95: null, samples: 0 },
        duration_ms: { avg: null, p50: null, p95: null, samples: 0 },
        avg_tps: null,
      },
      tokens: { input: 0, cache_read: 0, cache_write: 0, output: 0, total: 0, hit_rate: null },
    } : {
      requests: rs.length, success_rate: c.success_rate,
      avg_duration_ms: rs.length ? Math.round(rs.reduce((n, r) => n + r.durationMs, 0) / rs.length) : null,
      performance: performanceOf(rs),
      tokens: c.tokens,
    }
    return json<C.RequestPage>({
      requests: page.map((r) => toRequest(r, admin)),
      next_cursor: offset + limit < sorted.length ? String(offset + limit) : null,
      summary,
    })
  },
  "GET /requests/{seq}": ({ params, me }) => {
    const r = requests.find((x) => x.seq === Number(params.seq))
    if (!r) return fail(404, "请求记录不存在")
    if (!me!.admin && r.user !== me!.name) return fail(403, "只能查看自己的请求")
    return json<C.RequestDetail>(toRequest(r, me!.admin))
  },

  "GET /routing/rules": () => json<C.RoutingRules>(mockRoutingRules()),
  "POST /routing/rules": async (c) => {
    const b = await body<C.RoutingRuleInput>(c)
    if (!b?.pattern?.trim()) return fail(400, "请填写模型匹配模式")
    if (!b.targets?.length) return fail(400, "每一层至少要有一个目标（平台或账号）")
    if (routingRules.some((r) => r.pattern === b.pattern.trim())) return fail(409, `模型匹配模式 ${b.pattern.trim()} 已经有规则了`)
    routingRules.push(mockRuleFrom(routingNextID++, b, b.sort_order ?? routingRules.length))
    return json<C.RoutingRules>(mockRoutingRules())
  },
  "PUT /routing/rules/{id}": async (c) => {
    const id = Number(param(c, "id"))
    const i = routingRules.findIndex((r) => r.id === id)
    if (i < 0) return fail(404, "路由规则不存在")
    const b = await body<C.RoutingRuleInput>(c)
    if (!b?.pattern?.trim()) return fail(400, "请填写模型匹配模式")
    if (!b.targets?.length) return fail(400, "每一层至少要有一个目标（平台或账号）")
    if (routingRules.some((r) => r.id !== id && r.pattern === b.pattern.trim())) return fail(409, `模型匹配模式 ${b.pattern.trim()} 已经有规则了`)
    routingRules[i] = mockRuleFrom(id, b, b.sort_order ?? routingRules[i].sort_order)
    return json<C.RoutingRules>(mockRoutingRules())
  },
  "DELETE /routing/rules/{id}": (c) => {
    const id = Number(param(c, "id"))
    const i = routingRules.findIndex((r) => r.id === id)
    if (i < 0) return fail(404, "路由规则不存在")
    routingRules.splice(i, 1)
    return json<C.RoutingRules>(mockRoutingRules())
  },
  "POST /routing/rules/reorder": async (c) => {
    const b = await body<{ ids?: number[] }>(c)
    if (!b?.ids?.length || b.ids.length !== routingRules.length) return fail(400, "要写全部规则编号的顺序")
    const map = new Map(routingRules.map((r) => [r.id, r]))
    if (b.ids.some((id) => !map.has(id))) return fail(404, "路由规则不存在")
    routingRules = b.ids.map((id, i) => ({ ...map.get(id)!, sort_order: i }))
    return json<C.RoutingRules>(mockRoutingRules())
  },
  "POST /routing/simulate": async (c) => {
    const b = await body<{ model?: string }>(c)
    const model = b?.model?.trim() ?? ""
    if (!model) return fail(400, "请填写模型名")
    const rules = [...routingRules].sort((a, z) => Number(/[*?[\\]/.test(a.pattern)) - Number(/[*?[\\]/.test(z.pattern)) || a.sort_order - z.sort_order)
    const rule = rules.find((r) => r.enabled && mockMatch(r.pattern, model))
    const tiers = new Map<string, number>()
    const warnings: string[] = []
    if (rule) {
      const maxTier = rule.targets.reduce((m, t) => Math.max(m, t.tier), -1)
      for (const t of rule.targets) {
        for (const a of accounts) {
          if (a.enabled && ((t.type === "account" && a.id === t.target_id) || (t.type === "platform" && platformOfMock(a) === t.target_id))) {
            tiers.set(a.id, Math.min(tiers.get(a.id) ?? t.tier, t.tier))
          }
        }
      }
      if (rule.fallback_rest) for (const a of accounts) if (!tiers.has(a.id)) tiers.set(a.id, maxTier + 1)
    } else {
      for (const a of accounts) tiers.set(a.id, 0)
    }
    const now = Date.now()
    const candidates = accounts.filter((a) => tiers.has(a.id)).map((a) => {
      const tier = tiers.get(a.id)!
      const cool = a.cooldown && a.cooldown.until > now ? a.cooldown : null
      return { account: a.id, platform: platformOfMock(a), tier, available: a.enabled && !cool,
        ...(a.enabled ? (cool ? { reason: `冷却中（${cool.reason}）` } : {}) : { reason: "账号已停用" }) }
    }).sort((a, z) => a.tier - z.tier || a.account.localeCompare(z.account))
    return json<C.RoutingSimulation>({ model, rule_id: rule?.id, rule_pattern: rule?.pattern, fallback_rest: rule?.fallback_rest,
      candidates, warnings })
  },
  "GET /plugins": () => json<C.Plugins>(pluginsBody()),
  "POST /plugins": () => fail(409, "安装插件失败：模拟数据不支持在线安装"),
  "GET /plugins/log": () => json({ entries: [] }),
  "GET /plugins/{name}": ({ params }) => {
    const c = clientDefs.find((x) => x.id === params.name)
    if (c) {
      return json<C.PluginDetail>({
        plugin: null, state: pluginStates().find((s) => s.id === c.id) ?? null,
        converters: [{ name: c.id, plugin: c.id, auth: "", format: c.format, schema: clientSchema, defaults: { paths: c.paths, key_from: c.key_from, models_paths: c.models_paths } }],
        host_schema: { type: "object", properties: {} },
        settings: { value: clientSettings.get(c.id) ?? null, base: configState.hash },
        accounts: 0, compile: null,
      })
    }
    const p = plugins().find((x) => x.id === params.name)
    if (!p) return fail(404, `插件 ${String(params.name)} 不存在`)
    return json<C.PluginDetail>({
      plugin: p, state: pluginStates().find((s) => s.id === p.id) ?? null,
      converters: [{ name: p.id, plugin: p.id, auth: p.auths[0] ?? "oauth", format: "", schema: mockSchema, defaults: mockDefaults }],
      host_schema: mockHostSchema,
      settings: { value: null, base: configState.hash },
      accounts: accounts.filter((a) => a.plugin === p.id).length,
      compile: null,
    })
  },
  "DELETE /plugins/{name}": ({ params }) => {
    const users = accounts.filter((a) => a.plugin === params.name && a.enabled).map((a) => a.id)
    return users.length ? json<C.PluginConflict>({ error: `插件 ${String(params.name)} 正在使用：请先删除或停用这些账号：${users.join("、")}`, accounts: users, settings: false }, 409)
      : fail(409, "卸载插件失败：模拟数据不支持在线安装")
  },
  "POST /plugins/{name}/install": ({ params }) => fail(409, `插件 ${String(params.name)} 已安装`),
  "GET /platforms": () => json<C.Platforms>({ platforms: catalog }),
  "GET /harnesses": () => json<C.Harnesses>({ harnesses: harnessCatalog() }),
  "PUT /plugins/{name}/settings": async (c) => {
    const id = param(c, "name")
    const b = await body<C.SettingsSave>(c)
    if (!clientDefs.some((x) => x.id === id) || !b) return fail(400, "保存失败：模拟数据只能保存客户端插件的设置")
    const value = (b.settings ?? {}) as Record<string, unknown>
    const before = clientSettings.get(id) ?? null
    const diff = JSON.stringify(before ?? {}) === JSON.stringify(value) ? "" : `@@ plugin_settings.${id} @@`
    if (b.confirm && diff) clientSettings.set(id, value)
    return json<C.SettingsSaved>({ diff, before: JSON.stringify(before), after: JSON.stringify(value), written: Boolean(b.confirm && diff), base: configState.hash })
  },
  "PATCH /plugins/{name}": async (c) => {
    const cl = clientDefs.find((x) => x.id === param(c, "name"))
    if (cl) {
      const b = await body<C.PluginChange>(c)
      if (b?.name !== undefined) cl.title = b.name.trim()
      if (b?.note !== undefined) cl.note = b.note.trim()
      if (b?.harnesses !== undefined) {
        if (!b.harnesses.length) return fail(400, "保存 失败：请选择至少一个客户端")
        clientHarnesses.set(cl.id, b.harnesses)
      }
      return json(pluginStates().find((s) => s.id === cl.id))
    }
    const u = pluginDefs.find((x) => x.name === param(c, "name"))
    const b = await body<C.PluginChange>(c)
    if (!u) return fail(404, `插件 ${param(c, "name")} 不存在`)
    if (b?.name !== undefined) {
      const name = b.name.trim()
      if (!name || [...name].length > 32) return fail(400, "保存 失败：名称要 1 到 32 个字")
      if (pluginDefs.some((x) => x !== u && x.title.toLowerCase() === name.toLowerCase())) return fail(409, `保存 失败：名称 ${name} 已被别的插件使用`)
      u.title = name
    }
    if (b?.note !== undefined) u.note = b.note.trim()
    if (b?.auths !== undefined) u.auths = b.auths
    if (b?.platforms !== undefined) {
      if (!b.platforms.length) return fail(400, "保存 失败：请选择至少一个适用平台")
      u.platforms = b.platforms.map((n) => catalog.find((p) => p.name === n)).filter((p): p is C.PlatformDoc => !!p)
    }
    return json<C.Plugin>(plugins().find((p) => p.id === u.name)!)
  },
  "GET /client-updates": () => json<C.ClientUpdates>({ value: null, defaults: [], schema: {}, base: "mock", checked_at: "", clients: {} }),
  "PUT /client-updates": () => fail(400, "保存失败：模拟数据不支持保存"),
  "POST /client-updates/check": () => json({ rows: [] }),
  "POST /sync": async ({ url }) => {
    const only = url.searchParams.get("plugin")
    if (only && !pluginDefs.some((u) => u.name === only)) return fail(404, `插件 ${only} 不存在`)
    await delay(900)
    for (const a of accounts) if ((!only || a.plugin === only) && a.credentialState === "ok") a.fetchedAt = Date.now()
    return json<C.Plugins>(pluginsBody())
  },

  "GET /users": () => {
    const now = Date.now()
    return json<C.Users>({ users: users.map((u) => toUser(u, now)) })
  },
  "POST /users": async (c) => {
    const b = await body<C.NewUser>(c)
    if (!b?.name || !/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(b.name)) return fail(400, `用户名 "${b?.name ?? ""}" 须以字母或数字开头，只能包含字母、数字、_ . -`)
    if (users.some((u) => u.name === b.name)) return fail(409, `用户 ${b.name}：已存在`)
    if (b.admin && !b.password) return fail(400, "请输入管理员密码")
    users.push({ name: b.name, admin: b.admin, enabled: true, note: b.note, password: !!b.password, createdAt: Date.now(), passwordAt: b.password ? Date.now() : 0, lockedUntil: 0 })
    return json({ name: b.name }, 201)
  },
  "PATCH /users/{name}": async (c) => {
    const u = users.find((x) => x.name === param(c, "name"))
    if (!u) return fail(404, "用户不存在")
    const b = (await body<C.UserChange>(c)) ?? {}
    if (b.admin && !u.admin && !u.password && !b.password) return fail(400, `把 ${u.name} 设成管理员要同时给密码`)
    if (b.admin !== undefined) u.admin = b.admin
    if (b.enabled !== undefined) u.enabled = b.enabled
    if (b.note !== undefined) u.note = b.note
    if (b.password) [u.password, u.passwordAt] = [true, Date.now()]
    return noContent()
  },
  "PUT /users/{name}/password": async (c) => {
    const u = users.find((x) => x.name === param(c, "name"))
    if (!u) return fail(404, "用户不存在")
    const b = await body<C.SetPassword>(c)
    if (!b?.password || b.password.length < 1) return fail(400, "请输入密码")
    ;[u.password, u.passwordAt, u.lockedUntil] = [true, Date.now(), 0]
    if (u.name === session.get()) session.set(null)
    return noContent()
  },
  "DELETE /users/{name}": (c) => {
    const name = param(c, "name")
    const i = users.findIndex((x) => x.name === name)
    if (i < 0) return fail(404, "用户不存在")
    users.splice(i, 1)
    for (let j = keys.length - 1; j >= 0; j--) if (keys[j].user === name) keys.splice(j, 1)
    if (name === session.get()) session.set(null)
    return noContent()
  },

  "GET /keys": ({ me }) => {
    return json<C.Keys>({ keys: keys.filter((k) => me!.admin || k.user === me!.name).map(toKey) })
  },
  "POST /keys": async (c) => {
    const b = await body<C.CreateKey>(c)
    const owner = b?.user || c.me!.name
    if (!c.me!.admin && owner !== c.me!.name) return fail(403, "只能为自己创建 API 密钥")
    if (!b?.name || !/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(b.name)) return fail(400, `API 密钥名称 "${b?.name ?? ""}" 须以字母或数字开头，只能包含字母、数字、_ . -`)
    if (!users.some((u) => u.name === owner)) return fail(404, `用户 ${owner}：不存在`)
    if (keys.some((k) => k.name === b.name)) return fail(409, `API 密钥 ${b.name}：已存在`)
    if (b.key !== undefined && b.key !== "") {
      if (b.key.length < 16) return fail(400, "API 密钥至少 16 个字符")
      if (!/^[A-Za-z0-9_-]+$/.test(b.key)) return fail(400, "API 密钥只能包含字母、数字、_ -")
      if (keys.some((k) => k.secret === b.key)) return fail(409, "API 密钥已存在")
    }
    const secret = b.key || newSecret()
    keys.push({ name: b.name, user: owner, createdAt: Date.now(), secret })
    return json<C.NewKey>({ name: b.name, user: owner, key: secret }, 201)
  },
  "PATCH /keys/{name}": async (c) => {
    const k = keys.find((x) => x.name === param(c, "name"))
    const b = await body<C.MoveKey>(c)
    if (!k) return fail(404, "API 密钥不存在")
    if (!users.some((u) => u.name === b?.user)) return fail(404, `用户 ${b?.user}：不存在`)
    k.user = b!.user
    return noContent()
  },
  "DELETE /keys/{name}": (c) => {
    const i = keys.findIndex((x) => x.name === param(c, "name"))
    if (i < 0) return fail(404, "API 密钥不存在")
    if (!c.me!.admin && keys[i].user !== c.me!.name) return fail(403, "只能删除自己的 API 密钥")
    keys.splice(i, 1)
    return noContent()
  },

  "GET /config": () => json<C.ConfigStatus>({
    version: configState.version, hash: configState.hash, loaded_at: stamp(configState.loadedAt), last_error: configState.lastError,
    last_error_at: configState.lastErrorAt ? stamp(configState.lastErrorAt) : null, attempts: configState.attempts, failures: configState.failures,
  }),
  "GET /converters": () => json<C.Converters>({
    converters: [
      { name: "codex", plugin: "openai", auth: "oauth", format: "responses", schema: mockSchema, defaults: mockDefaults },
      { name: "anthropic-key", plugin: "anthropic", auth: "apikey", format: "claude", schema: mockSchema, defaults: mockDefaults },
    ],
  }),
  "GET /compile": () => json<C.CompileStatus>({ enabled: false, state: "off", running: "3f9a0c1e", manifest: null, pid: 4242 }),
  "GET /system/version": () => json<C.SystemVersion>({ version: sys.version, install: sys.install }),
  "GET /system/check-updates": () => json<C.VersionCheck>({ current: sys.version, latest: mockReleases[0].version, has_update: sys.version !== mockReleases[0].version,
    release: mockReleases[0], checked_at: stamp(Date.now())!, install: sys.install }),
  "POST /system/update": async () => {
    if (sys.install !== "release") return fail(400, sys.install === "docker" ? "Docker 部署请在服务器上运行 docker compose pull && docker compose up -d" : "源码构建请使用 git pull 更新")
    await delay(1500)
    if (sys.pending === mockReleases[0].version || sys.version === mockReleases[0].version) return json<C.UpdateResult>({ version: sys.version, need_restart: false, up_to_date: true })
    sys.pending = mockReleases[0].version
    return json<C.UpdateResult>({ version: sys.pending, need_restart: true })
  },
  "GET /system/rollback-versions": () => json<C.RollbackVersions>({ versions: mockReleases.filter((r) => r.version < sys.version).slice(0, 3) }),
  "POST /system/rollback": async (c) => {
    const b = await body<{ version: string }>(c)
    if (!mockReleases.some((r) => r.version === b?.version && r.version < sys.version)) return fail(400, "回退失败：只能回退到比当前旧的最近 3 个版本")
    await delay(1500)
    sys.pending = b!.version
    return json<C.UpdateResult>({ version: sys.pending, need_restart: true })
  },
  "POST /system/restart": async () => {
    await delay(800)
    if (sys.pending) sys.version = sys.pending
    sys.pending = ""
    return new HttpResponse(null, { status: 202 })
  },
}

/** 模拟的选项 Schema（照 sdk/opt.Schema 生成的写法，只留几项）。 */
const mockSignals = { type: "string", title: "处理方式", enum: ["retry_other", "cooldown", "retry_after", "return"], "x-enum-titles": ["切换账号", "冷却", "稍后重试", "返回错误"] }
const mockSchema = {
  type: "object", "x-order": ["models", "model_map", "exclude_models", "errors", "client_version", "headers", "replace_headers"],
  properties: {
    models: { type: "array", items: { type: "string" }, title: "模型白名单", description: "留空则支持所有模型，支持 * 通配", "x-group": "common" },
    model_map: { type: "object", additionalProperties: { type: "string" }, title: "模型映射", description: "* 只能放在末尾", "x-group": "common", "x-key-title": "请求模型", "x-value-title": "实际模型" },
    exclude_models: { type: "array", items: { type: "string" }, title: "排除模型", description: "支持 * 通配", "x-group": "common" },
    errors: {
      type: "array", title: "错误处理", "x-group": "common", "x-row-keys": ["status", "code"],
      "x-presets": [{ title: "限流", row: { status: 429, signal: "cooldown", cooldown: 60 } }, { title: "过载", row: { status: 529, signal: "retry_other" } }],
      items: {
        type: "object", "x-order": ["status", "code", "signal", "cooldown"], properties: {
          status: { type: "integer", title: "状态码" }, code: { type: "string", title: "错误码" }, signal: mockSignals,
          cooldown: { type: "integer", title: "冷却时长", minimum: 0, "x-unit": "秒" },
        },
      },
    },
    client_version: { type: "string", title: "客户端版本", description: "用于 User-Agent", "x-group": "advanced" },
    headers: {
      type: "array", title: "请求头", description: "添加、修改或删除请求头", "x-group": "common",
      items: { type: "object", "x-order": ["name", "value", "delete"], properties: { name: { type: "string", title: "名称" }, value: { type: "string", title: "值" }, delete: { type: "boolean", title: "删除" } } },
    },
    replace_headers: { type: "boolean", title: "不发送官方头", description: "仅发送上方的请求头", "x-group": "advanced" },
  },
}
const mockDefaults = { client_version: "1.0.0", model_map: {}, errors: [{ status: 401, signal: "retry_other" }, { status: 529, signal: "retry_other" }] }
const mockHostSchema = {
  type: "object", "x-order": ["base_url", "count_tokens"], properties: {
    base_url: { type: "string", title: "地址", description: "账号未填地址时使用", "x-group": "common" },
    count_tokens: { type: "string", title: "Token 计数方式", enum: ["local", "upstream"], "x-enum-titles": ["本地估算", "转发"], default: "local", "x-group": "advanced" },
  },
}

const oauthPending = new Map<string, { plugin: string; account: string; relogin: boolean }>()

/** 模拟的官方客户端（假数据）：插件名 → [客户端名, client_version, official check 查到的最新版]。 */
const mockClients: Record<string, [string, string, string]> = {
  anthropic: ["Claude Code", "2.1.358", ""], openai: ["Codex", "0.180.0", "0.181.0"], google: ["agy", "1.5.16", ""],
}

/** 模拟的客户端插件（照内置的三个：conv/claudecode、conv/codexcli、conv/openaicompat）。 */
const clientDefs = [
  { id: "claude_code", title: "Claude Code", note: "", format: "claude", paths: ["POST /v1/messages", "POST /v1/messages/count_tokens"], models_paths: ["GET /v1/models"],
    key_from: [{ header: "X-Api-Key" }, { header: "Authorization", scheme: "Bearer" }], harnesses: ["claude_code"] },
  { id: "codex_cli", title: "Codex", note: "", format: "responses", paths: ["POST /v1/responses", "POST /responses"], models_paths: ["GET /v1/models", "GET /models"],
    key_from: [{ header: "Authorization", scheme: "Bearer" }, { header: "X-Api-Key" }], harnesses: ["codex"] },
  { id: "openai_compatible", title: "OpenAI 兼容", note: "", format: "chat", paths: ["POST /v1/chat/completions", "POST /chat/completions"],
    models_paths: ["GET /v1/models", "GET /models"], key_from: [{ header: "Authorization", scheme: "Bearer" }, { header: "X-Api-Key" }],
    harnesses: ["cursor", "opencode", "pi"] },
]
/** 客户端目录（照 harness.Catalog）。图标借平台目录里同一家的。 */
const harnessDefs = [
  { name: "claude_code", title: "Claude Code", color: "#d97757", same: "anthropic" },
  { name: "codex", title: "Codex", color: "#10b981", same: "openai" },
  { name: "gemini_cli", title: "Gemini CLI", color: "#4285f4", same: "" },
  { name: "agy", title: "agy", color: "#a855f7", same: "antigravity" },
  { name: "cursor", title: "Cursor", color: "#000000", same: "" },
  { name: "opencode", title: "OpenCode", color: "#6b7280", same: "" },
  { name: "pi", title: "pi", color: "#0ea5e9", same: "" },
]
/** 客户端插件改过的适用客户端（插件编号 → 名字）。 */
const clientHarnesses = new Map<string, string[]>()

function harnessCatalog(): C.HarnessDoc[] {
  return harnessDefs.map((h) => {
    const pf = catalog.find((p) => p.name === h.same)
    const plugin = clientDefs.find((c) => (clientHarnesses.get(c.id) ?? c.harnesses).includes(h.name))
    return { name: h.name, title: h.title, color: h.color, icon: pf?.icon ?? "", icon_dark: pf?.icon_dark ?? "", format: (plugin?.format ?? "") as C.HarnessDoc["format"] }
  })
}

/** 客户端插件的设置（插件编号 → 改过的值），模拟数据能保存。 */
const clientSettings = new Map<string, Record<string, unknown>>()

/** 客户端插件的选项（llm.ClientCommon 的 Schema，照 opt.Schema 的写法）。 */
const clientSchema = {
  type: "object", "x-order": ["paths", "key_from", "models_paths"], "x-sections": [{ key: "connection", title: "连接" }, { key: "model", title: "模型" }],
  properties: {
    paths: { type: "array", title: "地址", description: "例 POST /v1/responses", items: { type: "string" }, "x-section": "connection", "x-section-order": 10, "x-ordered": true },
    key_from: {
      type: "array", title: "密钥位置", description: "读 rosetta 密钥的位置，按先后找", "x-section": "connection", "x-section-order": 20,
      items: { type: "object", "x-order": ["header", "scheme", "query"], properties: {
        header: { type: "string", title: "请求头", description: "例 X-Api-Key" },
        scheme: { type: "string", title: "前缀", description: "例 Bearer；空是整个头" },
        query: { type: "string", title: "查询参数", description: "例 key" },
      } },
    },
    models_paths: { type: "array", title: "模型列表地址", description: "例 GET /v1/models", items: { type: "string" }, "x-section": "model", "x-section-order": 10, "x-ordered": true },
  },
}

function clientPaths(id: string): string[] {
  const d = clientDefs.find((c) => c.id === id)
  return (clientSettings.get(id)?.paths as string[] | undefined) ?? d?.paths ?? []
}

function pluginStates(): C.PluginState[] {
  const ups: C.PluginState[] = pluginDefs.map((u) => {
    const [client, client_version, latest] = mockClients[u.name] ?? ["", "", ""]
    return {
      id: u.name, kind: "upstream", harnesses: [], name: u.title, note: u.note, version: "preset", running: "preset", removed: false, status: "active",
      plugin_version: "1.0.0", client, client_version, latest,
    }
  })
  const cls: C.PluginState[] = clientDefs.map((c) => ({
    id: c.id, kind: "client", harnesses: clientHarnesses.get(c.id) ?? c.harnesses, name: c.title, note: c.note, version: "preset", running: "preset", removed: false, status: "active",
    plugin_version: "1.0.0", client: "", client_version: "", latest: "",
  }))
  return [...cls, ...ups]
}

function pluginsBody(): C.Plugins {
  const inUse: Record<string, string[]> = {}
  for (const a of accounts) if (a.enabled) (inUse[a.plugin] ??= []).push(a.id)
  return { plugins: plugins(), states: pluginStates(), in_use: inUse, platforms: catalog, paths: Object.fromEntries(clientDefs.map((c) => [c.id, clientPaths(c.id)])) }
}

/** 平台目录：全部插件声明的平台（模拟数据里就是一开始的适用平台）。 */
const catalog: C.PlatformDoc[] = platformCatalog

function plugins(): C.Plugin[] {
  return pluginDefs.map((u) => {
    const accts = accounts.filter((a) => a.plugin === u.name && a.enabled)
    return {
      id: u.name, name: u.title, note: u.note, auths: u.auths, supported_auths: u.auths, formats: u.formats, base_urls: u.base_urls, converters: [u.name], platforms: u.platforms,
      settings: { base_url: "", count_tokens: "", disable_cooling: false, options: null }, models: u.models.length,
      accounts: accts.map((a) => ({ account: a.id, fetched_at: a.credentialState === "relogin" ? null : stamp(a.fetchedAt), error: a.modelsError, models: a.credentialState === "relogin" ? [] : u.models })),
      new_models: null,
    }
  })
}

/** 把 contract 的路径写成 msw 的写法：{id} → :id。 */
const mswPath = (p: string) => base + p.replace(/\{(\w+)\}/g, ":$1")

/** 没有参数的路径排前面：GET /accounts/batch 这类要先于 GET /accounts/{id} 匹配。 */
const ordered = [...endpoints].sort((a, b) => Number(a.path.includes("{")) - Number(b.path.includes("{")))

export const handlers = ordered.map((e) => {
  const k = `${e.method} ${e.path}` as EndpointKey
  const resolver: HttpResponseResolver = async ({ request, params }) => {
    await delay(120 + Math.random() * 180)
    const me = currentUser()
    if ((adminOnly.has(k) || loginOnly.has(k)) && !me) return fail(401, "未登录")
    if (adminOnly.has(k) && !me!.admin) return fail(403, "仅管理员可操作")
    const origin = request.headers.get("Origin")
    if (origin && e.method !== "GET" && new URL(origin).host !== new URL(request.url).host) return fail(403, "不接受跨站请求")
    return impl[k]({ request, params, me, url: new URL(request.url) })
  }
  const method = e.method.toLowerCase() as "get" | "post" | "put" | "patch" | "delete"
  return http[method](mswPath(e.path), resolver)
})

/** 模拟的批量导入：只认 JSON（不认 zip），按字段认格式，起名、查重同后端的规矩（简化）。 */
function mockImport(b: C.ImportBody, commit: boolean): C.ImportRow[] {
  const cpa: Record<string, string> = { claude: "anthropic", codex: "openai", antigravity: "google" }
  const taken = new Set(accounts.map((a) => a.id))
  const rows: C.ImportRow[] = []
  const row = (key: string, name: string, x: Partial<C.ImportRow>): C.ImportRow =>
    ({ key, format: "", plugin: "", platform: "", auth: "oauth", name, email: "", action: "fail", account: "", carried: [], dropped: [], renamed: false, ...x })
  for (const src of b.sources) {
    let v: unknown
    const stemName = src.name.replace(/\.json$/i, "")
    try {
      v = JSON.parse(new TextDecoder().decode(Uint8Array.from(atob(src.data), (ch) => ch.charCodeAt(0))))
    } catch {
      rows.push(row(src.name, stemName, { reason: "请输入有效 JSON：模拟数据不支持 zip" }))
      continue
    }
    const o = (v ?? {}) as Record<string, unknown>
    const list: Array<[string, string, Record<string, unknown>]> = Array.isArray(o.accounts)
      ? (o.accounts as Array<Record<string, unknown>>).map((x, i) => [`${src.name}#${i + 1}`, String(x.name ?? ""), x])
      : [[src.name, stemName, o]]
    for (const [key, rawName, x] of list) {
      const sub = Array.isArray(o.accounts)
      const typ = String(x.type ?? "")
      const plugin = sub ? ({ anthropic: "anthropic", openai: "openai", antigravity: "google" } as Record<string, string>)[String(x.platform)] ?? ""
        : x.type ? cpa[typ] ?? "" : b.plugin ?? ""
      const format = sub ? "sub2api" : x.type ? "cpa" : "rosetta"
      const cred = (sub ? x.credentials : x) as Record<string, unknown> | undefined
      const email = String(cred?.email ?? (x.extra as Record<string, unknown> | undefined)?.email_address ?? "")
      if (b.skip?.includes(key)) { rows.push(row(key, rawName, { format, plugin, email, action: "skip", reason: "未选择" })); continue }
      if (!plugin) { rows.push(row(key, rawName, { format, reason: `不支持 ${format === "cpa" ? "CPA" : "sub2api"} 的 ${typ || String(x.platform)} 账号` })); continue }
      const carried = (["proxy_url", "note", "notes"] as const).filter((k) => x[k] !== undefined).map((k) => ({ from: k, to: k === "proxy_url" ? "proxy" : k === "notes" ? "note" : k }))
      const dropped = (["prefix", "weight", "priority", "rate_multiplier"] as const).filter((k) => x[k] !== undefined).map((k) => ({ field: k, reason: k === "prefix" ? "不支持模型名前缀" : k === "priority" ? "优先级改在路由页配置" : "不支持此项" }))
      const same = accounts.find((a) => a.plugin === plugin && email && a.email.toLowerCase() === email.toLowerCase())
      if (same) { rows.push(row(key, same.id, { format, plugin, email, action: "update", account: same.id, dropped: carried.map((c) => ({ field: c.from, reason: "已有账号只更新凭证" })) })); continue }
      let name = b.names?.[key]
      const clean = rawName.replace(/[^A-Za-z0-9_.-]+/g, "-").replace(/^[_.-]+/, "").replace(/-+$/, "") || plugin
      if (name === undefined) {
        name = clean
        for (let i = 2; taken.has(name); i++) name = `${clean}-${i}`
      } else if (!/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(name)) { rows.push(row(key, name, { format, plugin, email, reason: `名称 "${name}" 须以字母或数字开头，只能包含字母、数字、_ . -`, carried, dropped })); continue }
      else if (taken.has(name)) { rows.push(row(key, name, { format, plugin, email, reason: `名称 ${name} 已存在`, carried, dropped })); continue }
      taken.add(name)
      rows.push(row(key, name, { format, plugin, email, action: "add", account: name, carried, dropped, renamed: name !== rawName }))
      if (commit) accounts.push({ ...accounts[0], id: name, plugin, auth: "oauth", createdAt: Date.now(), cooldown: null, disabledReason: "", email, usage: [], credits: undefined, credentialState: "ok", enabled: true })
    }
  }
  return rows
}
