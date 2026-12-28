import * as React from "react"

import { AccountName, PlatformTag } from "@/components/plugin-tag"
import { Segmented } from "@/components/segmented"
import { Card, CardAction, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { api, type Range, type Stats } from "@/api/client"
import { useLoad } from "@/hooks/use-load"
import { formatCount, formatDuration, formatRate, formatTPS } from "@/lib/format"

const dims = [
  { value: "model", label: "模型" },
  { value: "platform", label: "平台" },
  { value: "account", label: "账号" },
  { value: "key", label: "API 密钥" },
] as const

type Dim = (typeof dims)[number]["value"]

/** 名称格：平台、账号用原来的标签，模型和 key 用等宽字。 */
function Name({ by, value }: { by: Dim; value: string }) {
  if (by === "platform") return <PlatformTag platform={value} />
  if (by === "account") return <AccountName account={value} />
  return <span className="font-mono text-xs" title={value}>{value || "—"}</span>
}

function ms(v: number | null | undefined) {
  return v == null ? "—" : formatDuration(v)
}

/**
 * 性能统计（12-27 加）：按模型、平台、账号、API 密钥看成功请求的首字分位、耗时 p95、平均输出速度和缓存命中率。
 * 每行来自 /api/stats?metrics=1；没有成功请求的行显示 —。
 */
export function PerformanceCard({ range }: { range: Range }) {
  const [by, setBy] = React.useState<Dim>("model")
  const key = `${range}:${by}`
  const load = React.useCallback(async () => ({ key: `${range}:${by}`, stats: await api.stats({ range, by, limit: 20, metrics: 1 }) }), [range, by])
  const { data, error, reload } = useLoad(load)
  // useLoad 在参数变化时保留上一次的结果；范围或维度变了、新结果还没回来时，不能拿旧结果按新标签画。
  const fresh = data?.key === key
  const rows = fresh ? data.stats.rows : []
  return (
    <Card className="min-w-0">
      <CardHeader>
        <CardTitle>性能</CardTitle>
        <CardAction><Segmented label="性能分组" value={by} onChange={setBy} options={dims} /></CardAction>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {error ? <div className="text-sm text-destructive">{error} <button className="underline" onClick={reload}>重试</button></div> : null}
        {!fresh ? (error ? null : <Skeleton className="h-48 w-full" />) : rows.length === 0 ? (
          <p className="py-12 text-center text-sm text-muted-foreground">暂无请求</p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow className="text-xs">
                <TableHead>名称</TableHead>
                <TableHead className="text-right">请求数</TableHead>
                <TableHead className="text-right">成功率</TableHead>
                <TableHead className="text-right">首字 P50</TableHead>
                <TableHead className="text-right">首字 P95</TableHead>
                <TableHead className="text-right">耗时 P95</TableHead>
                <TableHead className="text-right" title="输出 token ÷ 总耗时（含首字等待）">整体速度</TableHead>
                <TableHead className="text-right" title="首字后的生成速度估算（含推理 token）">生成速度</TableHead>
                <TableHead className="pr-1 text-right">缓存命中率</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => <PerformanceRow key={r.key} row={r} by={by} />)}
            </TableBody>
          </Table>
        )}
      </CardContent>
    </Card>
  )
}

function PerformanceRow({ row, by }: { row: Stats["rows"][number]; by: Dim }) {
  const p = row.performance
  const ttft = p?.ttft_ms
  const duration = p?.duration_ms
  return (
    <TableRow className="tabular-nums">
      <TableCell className="max-w-56"><Name by={by} value={row.key} /></TableCell>
      <TableCell className="text-right font-mono">{formatCount(row.counts.requests)}</TableCell>
      <TableCell className="text-right font-mono">{formatRate(row.counts.success_rate, 1)}</TableCell>
      <TableCell className="text-right font-mono" title={ttft?.samples ? `样本 ${ttft.samples}` : "没有首字样本"}>{ms(ttft?.p50)}</TableCell>
      <TableCell className="text-right font-mono" title={ttft?.samples ? `样本 ${ttft.samples}` : "没有首字样本"}>{ms(ttft?.p95)}</TableCell>
      <TableCell className="text-right font-mono" title={duration?.samples ? `样本 ${duration.samples}` : "没有成功样本"}>{ms(duration?.p95)}</TableCell>
      <TableCell className="text-right font-mono">{formatTPS(p?.avg_tps)}</TableCell>
      <TableCell className="text-right font-mono" title={p?.decode_tps_samples ? `首字后估算，样本 ${p.decode_tps_samples}，含推理 token` : "没有首字后样本"}>
        {formatTPS(p?.avg_decode_tps)}
      </TableCell>
      <TableCell className="pr-1 text-right font-mono text-muted-foreground">{formatRate(row.counts.tokens.hit_rate, 1)}</TableCell>
    </TableRow>
  )
}
