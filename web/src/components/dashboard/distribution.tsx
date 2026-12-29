import * as React from "react"
import { Cell, Pie, PieChart } from "recharts"

import { AccountName, PlatformTag } from "@/components/platform-tag"
import { Segmented } from "@/components/segmented"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { ChartContainer } from "@/components/ui/chart"
import { Progress } from "@/components/ui/progress"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import type { Stats, StatsBy, Tokens } from "@/api/client"
import { formatCount, formatRate } from "@/lib/format"
import { cn } from "@/lib/utils"
import { platformColor, platformLabel } from "@/lib/vendor"

export type Dimension = Extract<StatsBy, "platform" | "model" | "account" | "user" | "key">

const allDimensions = [
  { value: "platform", label: "平台" },
  { value: "model", label: "模型" },
  { value: "account", label: "账号" },
  { value: "user", label: "用户" },
  { value: "key", label: "API 密钥" },
] as const satisfies readonly { value: Dimension; label: string }[]

/** 最多画几块。多出来的从第 MAX 块起合成“其他”；正好 MAX + 1 块且没有更多时全画。 */
const MAX = 8
const OTHER = "\u0000其他"
const otherColor = "color-mix(in oklab, var(--muted-foreground) 45%, transparent)"

/** 按什么量切：请求数，或 token 合计（contract 的 Tokens.total）。 */
type Measure = "requests" | "tokens"

const measures = [
  { value: "requests", label: "请求数" },
  { value: "tokens", label: "Token" },
] as const satisfies readonly { value: Measure; label: string }[]

/** hit 是这一块的缓存命中率：读 ÷（未缓存 + 读 + 写）；没有 token 时 null。 */
type Slice = { key: string; name: string; value: number; color: string; hit: number | null }

type TokenSum = Pick<Tokens, "input" | "cache_read" | "cache_write">

function hitOf(ts: readonly TokenSum[]) {
  let read = 0
  let all = 0
  for (const t of ts) {
    read += t.cache_read
    all += t.input + t.cache_read + t.cache_write
  }
  return all > 0 ? read / all : null
}

/**
 * 一组统计切成环形图的块（按请求数或 token 合计）：按数值从大到小，最多 8 块加“其他”。每块带缓存命中率。
 * 颜色按名次取 --chart-1 到 --chart-9；平台按平台的颜色取，颜色一样的第二个起调浅一点好分开。
 */
function slicesOf(stats: Stats, by: Dimension, measure: Measure): Slice[] {
  const valueOf = (c: Stats["total"]) => measure === "requests" ? c.requests : c.tokens.total
  const rows = stats.rows
    .map((r) => ({ key: r.key, name: r.key, value: valueOf(r.counts), hit: r.counts.tokens.hit_rate, tokens: r.counts.tokens }))
    .filter((r) => r.value > 0)
    .sort((a, b) => b.value - a.value)
  const others = stats.others ? valueOf(stats.others) : 0
  const fits = rows.length <= MAX + 1 && others === 0
  const shown = fits ? rows : rows.slice(0, MAX)
  const rest = fits ? 0 : rows.slice(MAX).reduce((n, r) => n + r.value, 0) + others
  const restHit = hitOf([...rows.slice(shown.length).map((r) => r.tokens), ...(stats.others ? [stats.others.tokens] : [])])
  const seen = new Map<string, number>()
  const out: Slice[] = shown.map((r, i) => {
    if (by !== "platform") return { ...r, color: `var(--chart-${i + 1})` }
    const base = platformColor(r.key)
    const n = seen.get(base) ?? 0
    seen.set(base, n + 1)
    return {
      ...r,
      name: platformLabel(r.key),
      color: n === 0 ? base : `color-mix(in oklab, ${base} ${Math.max(40, 100 - n * 30)}%, var(--card))`,
    }
  })
  if (rest > 0) out.push({ key: OTHER, name: "其他", value: rest, color: otherColor, hit: restHit })
  return out
}

const percent = (v: number, total: number) => total > 0 ? `${((v / total) * 100).toFixed(1)}%` : "—"

/**
 * 分布：一张卡片，切换平台、模型、账号、用户、Key，切换按请求数还是按 token；左边环形图，右边图例表（名字、数值、占比、缓存命中率）。
 * 悬停一块高亮表里那一行，悬停一行也高亮那一块；环中间写总数，悬停时写那一块。
 */
export function DistributionCard({ breakdown, only }: {
  breakdown: Partial<Record<Dimension, Stats>> | null
  /** 只给这几个维度（普通用户的用量页只有 Key、模型）。默认五个都给。 */
  only?: readonly Dimension[]
}) {
  const dimensions = only ? allDimensions.filter((d) => only.includes(d.value)) : allDimensions
  const [by, setBy] = React.useState<Dimension>(dimensions[0].value)
  const [measure, setMeasure] = React.useState<Measure>("requests")
  const [active, setActive] = React.useState<string | null>(null)
  const stats = breakdown?.[by] ?? null
  const slices = React.useMemo(() => stats ? slicesOf(stats, by, measure) : [], [stats, by, measure])
  const total = slices.reduce((n, s) => n + s.value, 0)
  const max = Math.max(1, ...slices.map((s) => s.value))
  const hot = slices.find((s) => s.key === active) ?? null
  const unit = measure === "requests" ? "请求数" : "Token"
  const single = slices.length === 1
  return (
    <Card className="min-w-0">
      <CardHeader>
        <CardTitle>分布</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Segmented label="分组方式" value={by} onChange={(v) => { setBy(v); setActive(null) }} options={dimensions} />
          <Segmented label="统计指标" value={measure} onChange={(v) => { setMeasure(v); setActive(null) }} options={measures} />
        </div>
        {!stats ? <Skeleton className="h-60 w-full" /> : slices.length === 0 ? (
          <p className="py-16 text-center text-sm text-muted-foreground">暂无请求</p>
        ) : (
          <div className="grid items-center gap-6 md:grid-cols-[240px_minmax(0,1fr)] lg:gap-10">
            <div className="relative mx-auto size-60">
              <ChartContainer config={{}} className="aspect-square size-60">
                <PieChart>
                  {/* 只有一块时不加间隔、描边、圆角：整圈的起止边会画成一道缺口（用户 11-27 报）。 */}
                  <Pie data={slices} dataKey="value" nameKey="name" innerRadius={78} outerRadius={112} paddingAngle={single ? 0 : 1}
                    cornerRadius={single ? 0 : 3} stroke={single ? "none" : "var(--card)"} strokeWidth={single ? 0 : 2} startAngle={90} endAngle={-270} isAnimationActive={false}
                    onMouseEnter={(_, i) => setActive(slices[i]?.key ?? null)} onMouseLeave={() => setActive(null)}>
                    {slices.map((s) => (
                      <Cell key={s.key} fill={s.color} fillOpacity={hot && hot.key !== s.key ? 0.35 : 1} className="cursor-pointer transition-[fill-opacity]" />
                    ))}
                  </Pie>
                </PieChart>
              </ChartContainer>
              <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center gap-0.5 text-center">
                <span className="max-w-32 truncate text-xs text-muted-foreground">{hot ? hot.name : "合计"}</span>
                <span className="text-2xl font-semibold tabular-nums">{formatCount(hot ? hot.value : total)}</span>
                <span className="text-xs text-muted-foreground tabular-nums">{hot ? percent(hot.value, total) : unit}</span>
              </div>
            </div>
            <Table className="table-fixed">
              <TableHeader>
                <TableRow className="text-xs hover:bg-transparent">
                  <TableHead className="pl-1 font-normal text-muted-foreground">名称</TableHead>
                  <TableHead className="hidden w-[38%] sm:table-cell" />
                  <TableHead className="w-20 text-right font-normal text-muted-foreground">{unit}</TableHead>
                  <TableHead className="w-16 text-right font-normal text-muted-foreground">占比</TableHead>
                  <TableHead className="w-20 pr-1 text-right font-normal text-muted-foreground">缓存命中率</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {slices.map((s) => (
                  <TableRow key={s.key} onMouseEnter={() => setActive(s.key)} onMouseLeave={() => setActive(null)}
                    data-state={hot?.key === s.key ? "selected" : undefined} className={cn(hot && hot.key !== s.key && "text-muted-foreground")}>
                    <TableCell className="pl-1">
                      <span className="flex items-center gap-2">
                        <span className="size-2.5 shrink-0 rounded-[3px]" style={{ background: s.color }} />
                        {s.key !== OTHER && by === "platform" ? <PlatformTag platform={s.key} /> : s.key !== OTHER && by === "account" ? <AccountName account={s.key} /> : (
                          <span className={cn("truncate", s.key === OTHER && "text-muted-foreground")} title={s.key === OTHER ? undefined : s.key}>{s.name}</span>
                        )}
                      </span>
                    </TableCell>
                    <TableCell className="hidden pl-4 sm:table-cell">
                      <Progress value={(s.value / max) * 100} aria-label={s.name} className="[&_[data-slot=progress-indicator]]:bg-(--bar) [&_[data-slot=progress-track]]:h-1.5"
                        style={{ "--bar": s.color } as React.CSSProperties} />
                    </TableCell>
                    <TableCell className="pl-4 text-right font-mono tabular-nums">{formatCount(s.value)}</TableCell>
                    <TableCell className="text-right font-mono text-muted-foreground tabular-nums">{percent(s.value, total)}</TableCell>
                    <TableCell className="pr-1 text-right font-mono text-muted-foreground tabular-nums">{formatRate(s.hit, 1)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
        )}
      </CardContent>
    </Card>
  )
}
