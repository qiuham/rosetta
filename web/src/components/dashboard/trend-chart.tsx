import * as React from "react"
import { Bar, BarChart, CartesianGrid, Line, LineChart, XAxis, YAxis } from "recharts"

import { Segmented } from "@/components/segmented"
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { ChartContainer, ChartLegend, ChartLegendContent, ChartTooltip, ChartTooltipContent, type ChartConfig } from "@/components/ui/chart"
import { Skeleton } from "@/components/ui/skeleton"
import { useIsMobile } from "@/hooks/use-mobile"
import type { Counts, Performance, Range, Stamp } from "@/api/client"
import { formatCount, formatDay, formatDuration, formatHour, formatHourSpan, formatRate, formatTPS } from "@/lib/format"

/** 按结果分颜色（口径同 contract 的 Outcome）。 */
const outcomeConfig = {
  ok: { label: "成功", color: "var(--success)" },
  upstream_error: { label: "服务出错", color: "var(--destructive)" },
  no_account: { label: "无可用账号", color: "#f97316" },
  quota: { label: "额度用完", color: "var(--warning)" },
  client_error: { label: "请求错误", color: "oklch(0.556 0 0)" },
  client_gone: { label: "客户端断开", color: "oklch(0.87 0 0)" },
} satisfies ChartConfig

/** token 的 4 个数，按分类色的固定顺序取色（contract 的 Tokens）。 */
const tokenConfig = {
  cache_read: { label: "缓存读取", color: "var(--chart-1)" },
  input: { label: "输入", color: "var(--chart-2)" },
  cache_write: { label: "缓存创建", color: "var(--chart-3)" },
  output: { label: "输出", color: "var(--chart-4)" },
} satisfies ChartConfig

const hitConfig = { hit_rate: { label: "缓存命中率", color: "var(--chart-1)" } } satisfies ChartConfig
const ttftConfig = { ttft_ms: { label: "首字耗时", color: "var(--chart-2)" } } satisfies ChartConfig
const tpsConfig = { tps: { label: "整体速度", color: "var(--chart-3)" } } satisfies ChartConfig
const tpmConfig = { tpm: { label: "每分钟 Token", color: "var(--chart-4)" } } satisfies ChartConfig

type Metric = "requests" | "tokens" | "hit_rate" | "ttft" | "tps" | "tpm"

const metrics = [
  { value: "requests", label: "请求数" },
  { value: "tokens", label: "Token" },
  { value: "hit_rate", label: "缓存命中率" },
  { value: "ttft", label: "首字" },
  { value: "tps", label: "速度" },
  { value: "tpm", label: "TPM" },
] as const satisfies readonly { value: Metric; label: string }[]

/**
 * 横轴每隔几根柱写一个标签（recharts 的 interval：隔开的根数）。固定步长，不让 recharts 按宽度估算着跳。
 * 今天：宽屏每 2 小时、窄屏每 4 小时；7 天：每天；30 天：宽屏每 2 天、窄屏每 5 天。
 */
function tickInterval(range: Range, narrow: boolean) {
  if (range === "today") return narrow ? 3 : 1
  if (range === "7d") return 0
  return narrow ? 4 : 1
}

/**
 * 趋势，六种看法（右上角切换，每种一根纵轴）：
 *   - 请求：堆叠柱，请求数按结果分颜色；
 *   - Token：堆叠柱，缓存读取、未缓存输入、缓存写入、输出；
 *   - 命中率：折线，缓存命中率（没有 token 的段断开）；
 *   - 首字：折线，平均首字耗时（没有流式成功样本的段断开）；
 *   - 速度：折线，整体输出速度（输出 token ÷ 总耗时，含首字等待；没有样本的段断开）；
 *   - TPM：折线，这一段时间槽里每分钟 token（四类 token 合计 ÷ 槽的分钟数；没 token 的槽断开，未结束的槽按完整槽长算）。
 * 今天按小时 24 根，7 天、30 天按天（北京时间）。
 */
export function TrendChart({ title, series, range, loading }: {
  title: string
  series: { from: Stamp; counts: Counts; performance?: Performance }[]
  range: Range
  loading?: boolean
}) {
  const [metric, setMetric] = React.useState<Metric>("requests")
  const slotMinutes = range === "today" ? 60 : 1440
  const data = React.useMemo(() => series.map((s) => {
    const t = s.counts.tokens
    const p = s.performance
    return {
      from: s.from ?? "", ...s.counts.outcomes,
      input: t.input, cache_read: t.cache_read, cache_write: t.cache_write, output: t.output, hit_rate: t.hit_rate,
      ttft_ms: p?.ttft_ms.avg ?? null, tps: p?.avg_tps ?? null, tpm: t.total > 0 ? t.total / slotMinutes : null,
    }
  }), [series, slotMinutes])
  const tick = range === "today" ? formatHour : formatDay
  const narrow = useIsMobile()
  const label = (v: unknown) => range === "today" ? formatHourSpan(String(v)) : formatDay(String(v))
  const xAxis = <XAxis dataKey="from" tickLine={false} axisLine={false} tickMargin={8} interval={tickInterval(range, narrow)} tickFormatter={tick} />
  const stacked = (config: ChartConfig) => {
    const keys = Object.keys(config)
    return (
      <ChartContainer config={config} className="aspect-auto h-[260px] w-full">
        <BarChart data={data} margin={{ left: 0, right: 4, top: 4 }} barCategoryGap="18%">
          <CartesianGrid vertical={false} />
          {xAxis}
          <YAxis axisLine={false} tickLine={false} width={52} allowDecimals={false} tickFormatter={(v: number) => formatCount(v)} />
          <ChartTooltip cursor={{ fill: "var(--muted)", opacity: 0.6 }} content={<ChartTooltipContent labelFormatter={label} indicator="dot" />} />
          {keys.map((k, i) => (
            <Bar key={k} dataKey={k} stackId="a" isAnimationActive={false} fill={`var(--color-${k})`} radius={i === keys.length - 1 ? [3, 3, 0, 0] : 0} />
          ))}
          <ChartLegend content={<ChartLegendContent className="flex-wrap gap-x-4 gap-y-1 [&>div]:whitespace-nowrap" />} />
        </BarChart>
      </ChartContainer>
    )
  }
  const line = (config: ChartConfig, key: string, tick: (v: number) => string, tip: (v: number) => string, yDomain?: [number, number]) => (
    <ChartContainer config={config} className="aspect-auto h-[260px] w-full">
      <LineChart data={data} margin={{ left: 0, right: 4, top: 8 }}>
        <CartesianGrid vertical={false} />
        {xAxis}
        <YAxis axisLine={false} tickLine={false} width={60} domain={yDomain} tickFormatter={tick} />
        <ChartTooltip content={<ChartTooltipContent labelFormatter={label} indicator="line"
          formatter={(v) => <span className="text-foreground tabular-nums">{tip(Number(v))}</span>} />} />
        <Line dataKey={key} type="monotone" stroke={`var(--color-${key})`} strokeWidth={2} dot={false} activeDot={{ r: 4 }}
          connectNulls={false} isAnimationActive={false} />
      </LineChart>
    </ChartContainer>
  )
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        <CardAction><Segmented label="指标" value={metric} onChange={setMetric} options={metrics} /></CardAction>
      </CardHeader>
      <CardContent>
      {loading && series.length === 0 ? <Skeleton className="h-[260px] w-full" /> : metric === "requests" ? stacked(outcomeConfig)
        : metric === "tokens" ? stacked(tokenConfig)
        : metric === "hit_rate" ? line(hitConfig, "hit_rate", (v) => formatRate(v, 0), (v) => `缓存命中率 ${formatRate(v, 1)}`, [0, 1])
        : metric === "ttft" ? line(ttftConfig, "ttft_ms", (v) => formatDuration(v), (v) => `首字 ${formatDuration(v)}`)
        : metric === "tps" ? line(tpsConfig, "tps", (v) => v >= 100 ? String(Math.round(v)) : v.toFixed(1), (v) => `整体速度 ${formatTPS(v)}`)
        : line(tpmConfig, "tpm", (v) => formatCount(v), (v) => `每分钟 ${formatCount(v)} Token`)}
      </CardContent>
    </Card>
  )
}
