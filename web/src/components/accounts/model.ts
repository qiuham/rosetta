/** 账号页的筛选、排序、问题判断。卡片和列表共用。 */
import { usageOf, type Account, type AuthKind, type BillingKind, type UsageWindow } from "@/api/client"
import type { Layout } from "@/components/collection"
import { balanceLevel, balanceTextClass, formatMoney, subscriptionSoon } from "@/lib/billing"
import { formatDay, formatLeft, formatShort } from "@/lib/format"
import { platformDoc, presetDoc } from "@/lib/vendor"

/**
 * 号的状态，照 sub2api 的四种（用户 11-29 定）：
 * 暂停（人工关的，不接请求，令牌刷新、查额度照做）> 错误（上游停用了，或凭据不能用）> 限流（在冷却）> 正常。
 */
export type AccountStatus = "active" | "limited" | "error" | "paused"
export const statusText: Record<AccountStatus, string> = { active: "正常", limited: "限流", error: "错误", paused: "暂停" }
export function statusOf(a: Account): AccountStatus {
  if (a.paused) return "paused"
  if (!a.enabled || a.credential_state !== "ok") return "error"
  return a.cooldown && !a.cooldown.model ? "limited" : "active"
}

/** 能查额度的号：套餐额度（quota）或有余额查询（balance）；由服务端按凭据槽位能力算。 */
export const canProbe = (a: Account) => a.usage_capability === "quota" || a.usage_capability === "balance"

/** 推理凭据槽位（账号的 inference_slot；旧数据没有 credentials 时按账号 auth 兜底）。 */
export const inferenceCredential = (a: Account) => a.credentials?.find((c) => c.slot === a.inference_slot)
  ?? a.credentials?.find((c) => c.required) ?? a.credentials?.find((c) => c.capabilities.includes("inference"))
export const inferenceIsOAuth = (a: Account) => {
  const p = inferenceCredential(a)
  return p ? p.kind === "oauth" : a.auth === "oauth"
}
export const inferenceKind = (a: Account) => inferenceCredential(a)?.kind ?? a.auth

export const billingLabel = (b: BillingKind | string | undefined) => b === "subscription" ? "订阅套餐" : b === "metered" ? "按量计费" : "-"

/** 号要显示的窗口（管整个号的优先；否则 Google 号取 Gemini 那组），按窗口长度排，同一长度只留一个。 */
export function shownUsage(a: Account): UsageWindow[] {
  const own = a.usage.filter((u) => !u.scope && u.window_minutes > 0)
  const grouped = a.usage.filter((u) => u.scope && u.window_minutes > 0)
  const preferred = platformDoc(a.platform)?.usage_scope
  const scope = (preferred ? grouped.find((u) => u.scope === preferred)?.scope : undefined) ?? grouped[0]?.scope
  const src = own.length ? own : scope ? grouped.filter((u) => u.scope === scope) : []
  const by = new Map<number, UsageWindow>()
  for (const u of src) if (!by.has(u.window_minutes)) by.set(u.window_minutes, u)
  return [...by.values()].sort((x, y) => x.window_minutes - y.window_minutes)
}

/** 分钟数对应的窗口语义名（5h、7d、month；别的按分钟数写）。 */
export function windowKind(minutes: number) {
  return minutes === 300 ? "5h" : minutes === 10080 ? "7d" : minutes === 43200 ? "month" : `${minutes}m`
}

/** 号还没查到额度（或查失败）时占位要画的窗口：按带额度能力的槽位声明的默认窗口。 */
export function placeholderWindows(a: Account): { minutes: number; kind: string }[] {
  const slots = presetDoc(a.platform, a.preset)?.slots
  const windows = slots
    ? (slots.find((s) => s.capabilities.includes("quota") && s.default_windows?.length) ?? slots.find((s) => s.default_windows?.length))?.default_windows
    : (a.credentials?.find((c) => c.capabilities.includes("quota") && c.default_windows?.length) ?? a.credentials?.find((c) => c.default_windows?.length))?.default_windows
  const minutes = windows ?? [300, 10080]
  return [...new Set(minutes)].map((m) => ({ minutes: m, kind: windowKind(m) }))
}

export type StatusFilter = "all" | AccountStatus
export type AuthFilter = "all" | AuthKind
export type BillingFilter = "all" | BillingKind
export type SortKey = "id" | "weekly" | "five" | "expires"

export const sortOptions: { value: SortKey; label: string }[] = [
  { value: "id", label: "名称" },
  { value: "weekly", label: "7d 用量" },
  { value: "five", label: "5h 用量" },
  { value: "expires", label: "令牌过期" },
]

const usage = (a: Account, minutes: number) => usageOf(a, minutes, platformDoc(a.platform)?.usage_scope)?.used_percent ?? -1
const time = (s: string | null | undefined) => (s ? Date.parse(s) : Number.POSITIVE_INFINITY)

/** 排序。用量从大到小；令牌到期从早到晚；编号按字母。 */
export function sortAccounts(list: Account[], key: SortKey) {
  const out = [...list]
  const by: Record<SortKey, (a: Account, b: Account) => number> = {
    id: (a, b) => a.id.localeCompare(b.id, "en", { numeric: true }),
    weekly: (a, b) => usage(b, 10080) - usage(a, 10080),
    five: (a, b) => usage(b, 300) - usage(a, 300),
    expires: (a, b) => time(a.expires_at) - time(b.expires_at),
  }
  return out.sort((a, b) => by[key](a, b) || a.id.localeCompare(b.id, "en", { numeric: true }))
}

/** 搜索：名字、邮箱、平台、备注、冷却原因、凭据状态、停用原因里有这段字（不分大小写）。 */
export function matches(a: Account, q: string) {
  if (!q) return true
  const s = q.toLowerCase()
  return [a.id, a.email, a.platform, a.preset, a.billing, a.note, a.cooldown?.reason, a.credential_state, a.disabled_reason].some((x) => x?.toLowerCase().includes(s))
}

/** 账号页记在浏览器里的选择（plan-web-v2 11.5：键 rosetta.accounts.view）。 */
export type View = { layout: Layout; tab: string; status: StatusFilter; auth: AuthFilter; billing: BillingFilter; sort: SortKey; pageSize: number; hidden: string[] }

// 11-27 列表加了卡片上有的每一项（列多，默认藏一半）：换一个键，以前存的“藏哪几列”不再用（新加的列按默认藏）。
export const viewKey = "rosetta.accounts.view.v2"
export const viewDefaults: View = {
  layout: "cards", tab: "all", status: "all", auth: "all", billing: "all", sort: "id", pageSize: 20,
  hidden: ["hit", "concurrency", "proxy", "custom", "models", "expires", "last", "created"],
}

/** 以前存的排序方式、状态筛选现在没有了（例如按优先级排、“启用”“异常”筛选）就用默认的。 */
export const fixView = (v: View): View => ({
  ...v,
  sort: sortOptions.some((o) => o.value === v.sort) ? v.sort : viewDefaults.sort,
  status: v.status === "all" || v.status in statusText ? v.status : viewDefaults.status,
  billing: v.billing === "subscription" || v.billing === "metered" ? v.billing : "all",
})

/** 套餐筛选的“全部”（v4-plans）。 */
export const allPlans = "all"

/** 套餐筛选：plan 是 allPlans 时都要；否则只要这个套餐的号。 */
export const planMatches = (a: Account, plan: string) => plan === allPlans || a.plan === plan

/**
 * 能藏的列：键、名字（“列设置”里用）。选择、名称、操作不能藏。卡片上有的每一项都有一列（用户 11-27 定）；
 * 默认显示常用的几列，别的默认藏（viewDefaults.hidden），能在“列设置”里勾出来。
 */
export const listColumns = [
  { id: "platform", label: "平台" },
  { id: "preset", label: "产品预设" },
  { id: "auth", label: "认证方式" },
  { id: "billing", label: "计费方式" },
  { id: "plan", label: "套餐名" },
  { id: "state", label: "状态" },
  { id: "enabled", label: "调度" },
  { id: "usage", label: "用量" },
  { id: "today", label: "今日 Token" },
  { id: "hit", label: "缓存命中" },
  { id: "cards", label: "重置卡" },
  { id: "balance", label: "余额" },
  { id: "concurrency", label: "并发数" },
  { id: "proxy", label: "代理" },
  { id: "custom", label: "自定义设置" },
  { id: "models", label: "模型数" },
  { id: "subscription", label: "订阅到期" },
  { id: "expires", label: "令牌过期" },
  { id: "last", label: "最近使用" },
  { id: "created", label: "创建时间" },
] as const

/** 模型清单一句话：“清单 23 个模型，11-26 10:02 拉的” / “没拉到：401 令牌过期” / “还没拉到清单”。 */
export function modelsLine(a: Account) {
  if (a.models_error) return { bad: true, text: `同步失败：${a.models_error}` }
  if (!a.models_fetched_at) return { bad: a.enabled || a.paused, text: "未同步模型" }
  return { bad: false, text: `${a.models} 个模型 · ${formatShort(a.models_fetched_at)}` }
}


/**
 * 订阅到期的文字和颜色（卡片一行 line、列表一格 short）：还早写日期“订阅 12-15 到期”/“12-15”；7 天内（用户 11-27 定，lib/billing.ts）写
 * “订阅 2d13h 后到期”/“2d13h 后”（黄）；过了写“订阅已过期”/“已过期”（红）。
 * 照 sub2api PlatformTypeBadge.vue 第 279 到 291 行（“到期 2026-07-20”）、CPA CodexQuotaBody.tsx 第 73 到 104 行（续期时间 + 还有多久）。
 */
export function subscriptionText(until: string, now = Date.now()) {
  const left = formatLeft(until, now)
  if (left === null) return { short: "已过期", line: "订阅已过期", tone: "text-destructive" }
  if (subscriptionSoon(until, now)) return { short: `${left} 后`, line: `订阅 ${left} 后到期`, tone: "text-amber-600 dark:text-amber-400" }
  return { short: formatDay(until), line: `订阅 ${formatDay(until)} 到期`, tone: "" }
}

/** 余额偏低、不足时的短话（照 sub2api admin/accounts.ts cnProviders.balanceLow“余额不足”）。 */
const levelWord = { ok: "", warn: "余额偏低", low: "余额不足" } as const

/**
 * API key 号的余额（v4-billing）：有余额查询的号才有（balance_query 不为 null）。没查过时 text 是“—”。
 * 例：{text: "¥ 23.50", tone: "", word: ""}；{text: "$ 0.31", tone: 红, word: "余额不足"}。
 */
export function balanceView(a: Account) {
  const q = a.balance_query
  if (!q) return null
  const { balance, balance_at: at, currency } = a.credits
  if (balance === null || !at) return { text: "—", tone: "text-muted-foreground", word: "", at: null }
  const level = balanceLevel(balance, q)
  return { text: formatMoney(balance, currency), tone: balanceTextClass[level], word: levelWord[level], at }
}

/** 号自己的设置项的中文名（Account.overrides 里不是平台选项的几项）；平台选项的中文名照选项的 Schema（CardActions.titles）。 */
export const overrideNames: Record<string, string> = { base_url: "地址", headers: "请求头", max_concurrency: "并发数", disable_cooling: "关闭冷却" }

/**
 * 重置卡（v3-credits）的短写法：张数（还能用几次）· 最早到期的剩余时间，例 {text: "4 · 3d14h", title: "重置卡 4 张，最早 12-01 04:01 到期"}。
 * 到期时刻不知道时只写张数；没有卡时 null。剩余时间用 formatLeft 的短写法（同额度行的重置时间）。
 */
export function cardsView(a: Account) {
  const c = a.credits
  if (c.cards <= 0) return null
  const at = c.cards_expire_at
  const left = at ? formatLeft(at) : null
  return {
    text: left ? `${c.cards} · ${left}` : String(c.cards),
    title: `重置卡 ${c.cards} 张${at ? `，最早 ${formatShort(at)} 到期` : ""}${c.cards_at ? `（${formatShort(c.cards_at)} 查询）` : ""}`,
  }
}

