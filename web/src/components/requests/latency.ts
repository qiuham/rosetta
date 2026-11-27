/**
 * 延迟分档（照 sub2api 的 utils/latencyHealth.ts）：总耗时 1 分钟内正常、1–3 分钟偏慢、3–5 分钟慢、5 分钟起严重。
 */
export type Severity = "good" | "warn" | "slow" | "critical"

function classify(ms: number, [warn, slow, critical]: readonly [number, number, number]): Severity {
  if (ms >= critical) return "critical"
  if (ms >= slow) return "slow"
  if (ms >= warn) return "warn"
  return "good"
}

export const durationSeverity = (ms: number) => classify(ms, [60_000, 180_000, 300_000])

export const severityText: Record<Severity, string> = {
  good: "",
  warn: "text-warning",
  slow: "text-orange-600 dark:text-orange-400",
  critical: "text-destructive",
}
