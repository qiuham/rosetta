import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import type { Stats } from "@/api/client"
import { formatChange, formatCount, formatRate } from "@/lib/format"
import { cn } from "@/lib/utils"

/**
 * 排行（plan-web-v2 10.4）：用得最多的前 10 名，列请求数、成功率、token、缓存命中率、比上一段多了还是少了（按请求数）。
 */
export function RankingTable({ title, stats, previous }: { title: string; stats: Stats | null; previous: Stats | null }) {
  const before = new Map(previous?.rows.map((r) => [r.key, r.counts.requests]) ?? [])
  return (
    <Card className="min-w-0">
      <CardHeader><CardTitle>{title}</CardTitle></CardHeader>
      <CardContent>
      {!stats ? <Skeleton className="h-48 w-full" /> : (
          <Table>
            <TableHeader>
              <TableRow className="text-xs">
                <TableHead className="w-8 px-1">#</TableHead>
                <TableHead>名称</TableHead>
                <TableHead className="text-right">请求数</TableHead>
                <TableHead className="text-right">成功率</TableHead>
                <TableHead className="text-right">Token</TableHead>
                <TableHead className="text-right">缓存命中率</TableHead>
                {previous ? <TableHead className="text-right">环比</TableHead> : null}
              </TableRow>
            </TableHeader>
            <TableBody>
              {stats.rows.slice(0, 10).map((r, i) => {
                const now = r.counts.requests
                const change = formatChange(now, before.get(r.key) ?? 0)
                return (
                  <TableRow key={r.key} className="font-mono text-xs tabular-nums">
                    <TableCell className="px-1 text-muted-foreground">{i + 1}</TableCell>
                    <TableCell className="font-sans text-sm font-medium">{r.key}</TableCell>
                    <TableCell className="text-right">{formatCount(r.counts.requests)}</TableCell>
                    <TableCell className="text-right">{formatRate(r.counts.success_rate, 1)}</TableCell>
                    <TableCell className="text-right">{formatCount(r.counts.tokens.total)}</TableCell>
                    <TableCell className="text-right">{formatRate(r.counts.tokens.hit_rate, 1)}</TableCell>
                    {previous ? <TableCell className={cn("text-right", change.startsWith("+") || change === "新" ? "text-success" : change.startsWith("-") ? "text-destructive" : "text-muted-foreground")}>{change}</TableCell> : null}
                  </TableRow>
                )
              })}
              {stats.rows.length === 0 ? (
                <TableRow><TableCell colSpan={previous ? 7 : 6} className="h-20 text-center text-muted-foreground">暂无请求</TableCell></TableRow>
              ) : null}
            </TableBody>
          </Table>
      )}
      </CardContent>
    </Card>
  )
}
