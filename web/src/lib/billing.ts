/**
 * 额度条的颜色、订阅快到期、API key 号余额的标色和写法（v4-billing）。全站同一套：卡片、列表、按模型的额度都用这里的。
 * 不引别的文件：node --test 直接读（web/e2e/billing.test.mjs）。
 */

/** 额度条的四档：用得少、过半、快满、满了。 */
export type UsageLevel = "ok" | "half" | "high" | "full"

/**
 * 已用百分比到多少换档：50% 起黄，80% 起红，100% 深红（用户 11-27 定的四档：用得少绿、过半黄、快满红、满了深红）。
 * 两家的界线：sub2api 账号额度条 75% 黄、90% 红（frontend/src/components/account/UsageProgressBar.vue 第 140 到 156 行），
 * 订阅额度条 70% 橙、90% 红（components/common/SubscriptionProgressMini.vue 第 239 到 249 行）；CPA 按剩余量 ≥70% 绿、
 * ≥30% 琥珀、<30% 红，即已用 30% 黄、70% 红（src/features/quota/components/QuotaMeter.tsx 第 12、13 行）。
 * 颜色照 sub2api：green-500、amber-500、red-500；满了两家都没有单独一档，用 red-800（深色主题 red-700）。
 */
export const usageSteps = { half: 50, high: 80, full: 100 } as const

export function usageLevel(percent: number): UsageLevel {
  if (percent >= usageSteps.full) return "full"
  if (percent >= usageSteps.high) return "high"
  if (percent >= usageSteps.half) return "half"
  return "ok"
}

/** 条的颜色（shadcn Progress 的 indicator）。 */
export const usageBarClass: Record<UsageLevel, string> = {
  ok: "[&_[data-slot=progress-indicator]]:bg-green-500",
  half: "[&_[data-slot=progress-indicator]]:bg-amber-500",
  high: "[&_[data-slot=progress-indicator]]:bg-red-500",
  full: "[&_[data-slot=progress-indicator]]:bg-red-800 dark:[&_[data-slot=progress-indicator]]:bg-red-700",
}

/** 百分比文字的颜色（照 sub2api 的 text-amber-600 dark:text-amber-400、text-red-600 dark:text-red-400）。 */
export const usageTextClass: Record<UsageLevel, string> = {
  ok: "text-foreground",
  half: "text-amber-600 dark:text-amber-400",
  high: "text-red-600 dark:text-red-400",
  full: "font-semibold text-red-800 dark:text-red-500",
}

/** 订阅到期还剩不到这么久时标黄（用户 11-27 定：7 天）。 */
export const subscriptionSoonMs = 7 * 24 * 3_600_000

/** 订阅快到期：还没到期，并且剩下不到 7 天。 */
export const subscriptionSoon = (until: string, now: number) => {
  const left = Date.parse(until) - now
  return left > 0 && left <= subscriptionSoonMs
}

/** 余额的三档：够、偏低（黄）、不足（红）。 */
export type BalanceLevel = "ok" | "warn" | "low"

/** 余额低于 low_below 是不足，低于 warn_below 是偏低（界线是 0 时不看这一条）。 */
export function balanceLevel(balance: number, q: { warn_below: number; low_below: number }): BalanceLevel {
  if (q.low_below > 0 && balance < q.low_below) return "low"
  if (q.warn_below > 0 && balance < q.warn_below) return "warn"
  return "ok"
}

export const balanceTextClass: Record<BalanceLevel, string> = {
  ok: "text-foreground",
  warn: "text-amber-600 dark:text-amber-400",
  low: "text-red-600 dark:text-red-400",
}

const currencySign: Record<string, string> = { CNY: "¥", USD: "$" }

/**
 * 余额带币种：“¥ 23.50”“$ 4.12”；100 以上不写小数（“¥ 236”）。人民币、美元写符号，别的写代码（“EUR 3.00”），没有币种只写数。
 * 写法照 sub2api CNProviderBalanceCell.vue formatEntry（第 111 到 114 行）。
 */
export function formatMoney(balance: number, currency: string) {
  const n = Math.abs(balance) >= 100 ? balance.toFixed(0) : balance.toFixed(2)
  const sign = currencySign[currency] ?? currency
  return sign ? `${sign} ${n}` : n
}

/**
 * 额度窗口标签的颜色（用户 11-29 定：5h、7d 标签分开颜色）：5 小时天蓝、每周紫；别的窗口灰。不和用量的绿、黄、红撞色。
 * badge 是卡片上带底色的标签，text 是列表里不带底色的小字。
 */
export function windowTone(minutes: number, kind?: string): { badge: string; text: string } {
  if (kind === "5h" || (kind === undefined && minutes === 300)) return { badge: "bg-sky-500/15 text-sky-700 dark:text-sky-300", text: "text-sky-600 dark:text-sky-400" }
  if (kind === "7d" || (kind === undefined && minutes === 10080)) return { badge: "bg-violet-500/15 text-violet-700 dark:text-violet-300", text: "text-violet-600 dark:text-violet-400" }
  if (kind === "month" || (kind === undefined && minutes === 43200)) return { badge: "bg-emerald-500/15 text-emerald-700 dark:text-emerald-300", text: "text-emerald-600 dark:text-emerald-400" }
  return { badge: "text-muted-foreground", text: "text-muted-foreground" }
}
