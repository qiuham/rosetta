/** 时刻一律按北京时间显示，和看网页的电脑在哪个时区无关。 */

const dateTime = new Intl.DateTimeFormat("zh-CN", {
  timeZone: "Asia/Shanghai",
  year: "numeric",
  month: "2-digit",
  day: "2-digit",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
})

function parts(value: string) {
  const out: Record<string, string> = {}
  for (const p of dateTime.formatToParts(new Date(value))) out[p.type] = p.value
  return out
}

/** 2026-11-20 10:29:00；null 写 —。 */
export function formatTime(value: string | null | undefined) {
  if (!value) return "—"
  const p = parts(value)
  return `${p.year}-${p.month}-${p.day} ${p.hour}:${p.minute}:${p.second}`
}

/** 11-20 10:29；null 写 —。 */
export function formatShort(value: string | null | undefined) {
  if (!value) return "—"
  const p = parts(value)
  return `${p.month}-${p.day} ${p.hour}:${p.minute}`
}

/** 10:00（整点的小时，图表横轴用）。 */
export function formatHour(value: string | null | undefined) {
  if (!value) return ""
  const p = parts(value)
  return `${p.hour}:${p.minute}`
}

/** 10:00–11:00（从这个整点起的 1 小时，图表悬停用）。 */
export function formatHourSpan(value: string | null | undefined) {
  if (!value) return ""
  return `${formatHour(value)}–${formatHour(new Date(Date.parse(value) + 3_600_000).toISOString())}`
}

/**
 * 一段时长的短写法（照 sub2api 账号列表的倒计时 `Xd Yh` / `Xh Ym` / `Ym`，见 utils/format.ts formatCountdown、
 * UsageProgressBar.vue formatResetTime；这里去掉中间空格）：天 d、时 h、分 m、秒 s，从最大的一段起最多写两段，第二段是 0 就不写。
 * 例：2d13h、2d、5h12m、45m、1m5s、30s。不到 1 秒写 0s。
 */
export function formatSpan(ms: number) {
  const sec = Math.max(0, Math.floor(ms / 1000))
  const units: [number, string][] = [[Math.floor(sec / 86400), "d"], [Math.floor(sec / 3600) % 24, "h"], [Math.floor(sec / 60) % 60, "m"], [sec % 60, "s"]]
  const first = units.findIndex(([n]) => n > 0)
  if (first < 0) return "0s"
  const [n1, u1] = units[first]
  const next = units[first + 1]
  return next && next[0] > 0 ? `${n1}${u1}${next[0]}${next[1]}` : `${n1}${u1}`
}

/**
 * 离某个时刻还有多久，短写法：2d13h、5h12m、45m、30s。到 1 分钟以上只写到分（页面每分钟更新一次，不写秒）。
 * 已经过了或没有时刻时返回 null，由调用的地方写“已重置”“已过期”。全站的倒计时（额度重置、令牌过期、冷却恢复）都用它。
 */
export function formatLeft(value: string | null | undefined, now = Date.now()) {
  if (!value) return null
  const ms = new Date(value).getTime() - now
  if (!(ms > 0)) return null
  return formatSpan(ms >= 60_000 ? Math.floor(ms / 60_000) * 60_000 : ms)
}

/**
 * 额度窗口的名称：按分钟数写短写法，单位同 formatSpan（d、h、m）。例：300 → 5h，10080 → 7d，43200 → 1m（月度），60 → 1h，1440 → 1d，90 → 1h30m。
 * 照 sub2api 的账号额度条（i18n/locales/zh/admin/accounts.ts 第 361、362 行 window5h “5h”、windowWeekly “7d”）。
 */
export function windowName(minutes: number, kind?: string) {
  if (kind === "month" || minutes === 43200) return "1m"
  if (kind === "5h") return "5h"
  if (kind === "7d") return "7d"
  if (kind && /^\d+m$/.test(kind)) return formatSpan(Number(kind.slice(0, -1)) * 60_000)
  return formatSpan(minutes * 60_000)
}

/** 输出速度：125.4 tok/s；没有样本写 —。 */
export function formatTPS(v: number | null | undefined) {
  if (v === null || v === undefined || !Number.isFinite(v)) return "—"
  return `${v >= 100 ? v.toFixed(0) : v.toFixed(1)} tok/s`
}

/** 耗时：不到 1 秒写 350ms，不到 1 分钟写 1.2s，再长用 formatSpan（1m5s、1h2m）。照 sub2api UsageTable.vue formatDuration。 */
export function formatDuration(ms: number) {
  if (ms < 1000) return `${Math.round(ms)}ms`
  if (ms < 60_000) return `${(ms / 1000).toFixed(1)}s`
  return formatSpan(ms)
}

/** 凭据状态的中文。 */
export function credentialText(state: string) {
  if (state === "ok") return "正常"
  if (state === "relogin") return "需要重新授权"
  if (state === "needs_human") return "需人工处理"
  return "凭证读取失败"
}

/** 冷却原因的中文。 */
export function reasonText(reason: string) {
  const map: Record<string, string> = {
    window_exhausted: "额度用完",
    rate_limited: "限流",
    auth: "授权无效",
    capacity: "过载中",
    manual: "手动解除",
  }
  return map[reason] ?? reason
}

/** 把 datetime-local 输入框的值（按北京时间理解）写成 RFC 3339。空串返回 undefined。 */
export function beijingInput(value: string) {
  if (!value) return undefined
  return `${value.length === 16 ? `${value}:00` : value}+08:00`
}

/** 北京时间今天 0 点，写成 RFC 3339，例如 2026-11-20T00:00:00+08:00。 */
export function beijingMidnight(now = new Date()) {
  const p = parts(now.toISOString())
  return `${p.year}-${p.month}-${p.day}T00:00:00+08:00`
}

/**
 * 计数（请求数、Token）写短：1284 → 1.3K，172,000,000 → 172M，不到 1000 写原数。三位有效数字以内留一位小数，“1.0K”写“1K”。
 * 照 CPA src/utils/format.ts formatCompactNumber（第 40 到 70 行）；sub2api 账号额度条的 Token 数也写 K、M（utils/format.ts formatCompactNumber）。
 */
export function formatCount(n: number) {
  if (!Number.isFinite(n)) return "—"
  const units = ["", "K", "M", "B", "T"]
  const sign = n < 0 ? "-" : ""
  let x = Math.abs(n), tier = 0
  while (x >= 1000 && tier < units.length - 1) {
    x /= 1000
    tier++
  }
  let r = tier === 0 ? Math.round(x) : Number(x.toFixed(x < 100 ? 1 : 0))
  if (r >= 1000 && tier < units.length - 1) {
    r = 1
    tier++
  }
  return `${sign}${r}${units[tier]}`
}

/** 比例写成百分数：0.99823 → 99.82%；null 写 —。 */
export function formatRate(r: number | null | undefined, digits = 2) {
  if (r === null || r === undefined || !Number.isFinite(r)) return "—"
  return `${(r * 100).toFixed(digits)}%`
}

/** 字节：1536 → 1.5 KB。 */
export function formatBytes(n: number) {
  if (n < 1024) return `${Math.round(n)} B`
  if (n < 1024 ** 2) return `${(n / 1024).toFixed(1)} KB`
  if (n < 1024 ** 3) return `${(n / 1024 ** 2).toFixed(1)} MB`
  return `${(n / 1024 ** 3).toFixed(2)} GB`
}

/** 北京时间的月日：11-20。 */
export function formatDay(value: string | null | undefined) {
  if (!value) return ""
  const p = parts(value)
  return `${p.month}-${p.day}`
}

/** 比上一段：+12.3% 或 -4.0%；上一段是 0 时写“新”。 */
export function formatChange(now: number, before: number) {
  if (before === 0) return now === 0 ? "—" : "新"
  const d = (now - before) / before
  return `${d >= 0 ? "+" : ""}${(d * 100).toFixed(1)}%`
}

/** 毫秒时刻写成带 +08:00 的 RFC 3339，例如 2026-11-20T10:30:00+08:00（地址栏、接口参数用）。 */
export function beijingStamp(ms: number) {
  const p = parts(new Date(ms).toISOString())
  return `${p.year}-${p.month}-${p.day}T${p.hour}:${p.minute}:${p.second}+08:00`
}

/** 回复方式（contract 的 Transport）：用英文缩写（用户 11-29 定）。HTTP 一次回完、SSE 流式、WS WebSocket。 */
export const transportText: Record<string, string> = { http: "HTTP", sse: "SSE", ws: "WS" }

/** 请求结果（contract 的 Outcome）的中文。 */
export const outcomeText: Record<string, string> = {
  ok: "成功",
  upstream_error: "服务出错",
  no_account: "无可用账号",
  quota: "额度用完",
  client_error: "请求错误",
  client_gone: "客户端断开",
}
