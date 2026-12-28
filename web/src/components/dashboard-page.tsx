import * as React from "react"

import { AvailabilityBoard } from "@/components/dashboard/availability"
import { DistributionCard, type Dimension } from "@/components/dashboard/distribution"
import { PerformanceCard } from "@/components/dashboard/performance"
import { StatCard } from "@/components/dashboard/stat-card"
import { TrendChart } from "@/components/dashboard/trend-chart"
import { PageHeader } from "@/components/page-header"
import { Segmented } from "@/components/segmented"
import { LoadError } from "@/components/states"
import { Badge } from "@/components/ui/badge"
import { api, type Range, type Stats } from "@/api/client"
import { useLoad } from "@/hooks/use-load"
import { formatCount, formatDuration, formatRate, formatTPS } from "@/lib/format"
import { ranges } from "@/lib/stats"

/** 分布要用的统计：五个维度一次要来（平台的颜色按平台定）。 */
function useBreakdown(range: Range) {
  const load = React.useCallback(async () => {
    const bys: Dimension[] = ["platform", "model", "account", "user", "key"]
    const stats = await Promise.all(bys.map((by) => api.stats({ range, by, limit: 50 })))
    return { stats: Object.fromEntries(bys.map((b, i) => [b, stats[i]])) as Record<Dimension, Stats> }
  }, [range])
  return useLoad(load)
}

/**
 * 仪表盘（plan-web-v2 10.4）：号、请求、模型、成功率、流量、token、缓存命中率 7 个数字；趋势（请求、token、命中率）；可用性状态条；
 * 按平台、模型、账号、用户、key 的分布（一张环形图切换）。顶上选今天、7 天、30 天。
 */
export function DashboardPage() {
  const [range, setRange] = React.useState<Range>("today")
  const load = React.useCallback(() => api.dashboard(range), [range])
  const { data: d, error, loading, reload } = useLoad(load)
  const bd = useBreakdown(range)
  const c = d?.counts
  return (
    <>
      <PageHeader
        title="仪表盘"
        actions={<Segmented label="时间范围" value={range} onChange={setRange} options={ranges} />}
      />
      {error ? <LoadError message={error} onRetry={reload} /> : null}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4 2xl:grid-cols-6">
        <StatCard label="账号" loading={loading && !d} value={d?.accounts.total}
          badge={d ? <Badge variant={d.accounts.problem ? "destructive" : "outline"}>{d.accounts.problem ? `异常 ${d.accounts.problem}` : "正常"}</Badge> : null} />
        <StatCard label="请求数" loading={loading && !d} value={c ? formatCount(c.requests) : ""} />
        <StatCard label="模型" loading={loading && !d} value={d?.models.listed} />
        <StatCard label="成功率" loading={loading && !d} value={formatRate(c?.success_rate)} />
        <StatCard label="每分钟请求数" loading={loading && !d} value={d ? d.traffic.requests_per_min.toFixed(1) : ""} />
        <StatCard label="每分钟 Token" loading={loading && !d} value={d ? formatCount(d.traffic.tokens_per_min) : ""} />
        <StatCard label="平均首字" loading={loading && !d} value={d?.performance.ttft_ms.avg != null ? formatDuration(d.performance.ttft_ms.avg) : "—"} />
        <StatCard label="整体速度" loading={loading && !d} value={formatTPS(d?.performance.avg_tps)} />
        <StatCard label="生成速度（估算）" loading={loading && !d} value={formatTPS(d?.performance.avg_decode_tps)} />
        <StatCard label="Token" loading={loading && !d} value={c ? formatCount(c.tokens.total) : ""} />
        <StatCard label="缓存命中率" loading={loading && !d} value={formatRate(c?.tokens.hit_rate, 1)} />
      </div>

      <TrendChart title="趋势" series={d?.series ?? []} range={range} loading={loading} />

      <AvailabilityBoard title="可用性" />

      {bd.error ? <LoadError message={bd.error} onRetry={bd.reload} /> : null}
      <DistributionCard breakdown={bd.data?.stats ?? null} />
      <PerformanceCard range={range} />
    </>
  )
}
