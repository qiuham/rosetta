import { durationSeverity, severityText } from "@/components/requests/latency"
import { ToneBadge } from "@/components/tone-badge"
import type { RequestRow } from "@/api/client"
import { formatCount, formatDuration, formatRate, outcomeText } from "@/lib/format"
import type { Tone } from "@/lib/tone"
import { cn } from "@/lib/utils"

/** 结果的颜色：成功绿、额度用完黄、客户端那边的灰、别的红。 */
function outcomeTone(o: RequestRow["outcome"]): Tone {
  if (o === "ok") return "green"
  if (o === "quota") return "yellow"
  if (o === "client_gone" || o === "client_error") return "dim"
  return "red"
}

export function OutcomeBadge({ row }: { row: Pick<RequestRow, "outcome" | "status"> }) {
  return (
    <ToneBadge tone={outcomeTone(row.outcome)} className="tabular-nums">
      {row.status === 0 ? "已断开" : row.status}{row.outcome !== "ok" ? ` ${outcomeText[row.outcome]}` : ""}
    </ToneBadge>
  )
}

/** 总耗时，按快慢上色。 */
export function Ms({ ms }: { ms: number }) {
  return <span className={cn("tabular-nums", severityText[durationSeverity(ms)])}>{formatDuration(ms)}</span>
}

/** 一行的 token：合计和缓存命中率，例“10.6 万 · 84.6%”；悬停看 4 个数。拿不到用量时写 —。 */
export function TokenCell({ tokens: t }: { tokens: RequestRow["tokens"] }) {
  if (!t) return <span className="text-muted-foreground">—</span>
  const title = `输入 ${t.input}，缓存读取 ${t.cache_read}，缓存创建 ${t.cache_write}，输出 ${t.output}`
  return (
    <span className="tabular-nums" title={title}>
      {formatCount(t.total)} <span className="text-muted-foreground">· {formatRate(t.hit_rate, 1)}</span>
    </span>
  )
}
