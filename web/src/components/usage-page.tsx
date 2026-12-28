import * as React from "react"

import { DistributionCard } from "@/components/dashboard/distribution"
import { RankingTable } from "@/components/dashboard/ranking"
import { StatCard } from "@/components/dashboard/stat-card"
import { TrendChart } from "@/components/dashboard/trend-chart"
import { PageHeader } from "@/components/page-header"
import { Segmented } from "@/components/segmented"
import { LoadError } from "@/components/states"
import { api, type Range } from "@/api/client"
import { useLoad } from "@/hooks/use-load"
import { formatCount, formatRate, formatTime } from "@/lib/format"
import { ranges } from "@/lib/stats"

const keyAndModel = ["key", "model"] as const

/**
 * 普通用户的“用量”：只看自己的（服务端按会话收窄到自己）。请求数、成功率、token、缓存命中率、最近使用；
 * 趋势；按 key、按模型分开看。
 */
export function UsagePage() {
  const [range, setRange] = React.useState<Range>("7d")
  const load = React.useCallback(async () => {
    const [series, byKey, byModel] = await Promise.all([
      api.stats({ range, by: range === "today" ? "hour" : "day", metrics: 1 }),
      api.stats({ range, by: "key" }),
      api.stats({ range, by: "model" }),
    ])
    return { series, byKey, byModel }
  }, [range])
  const { data, error, loading, reload } = useLoad(load)
  const t = data?.series.total
  const last = data?.byKey.rows.map((r) => r.last_used_at).filter(Boolean).sort().at(-1) ?? null
  return (
    <>
      <PageHeader title="用量" actions={<Segmented label="时间范围" value={range} onChange={setRange} options={ranges} />} />
      {error ? <LoadError message={error} onRetry={reload} /> : null}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-3 xl:grid-cols-5">
        <StatCard label="请求数" loading={loading && !data} value={t ? formatCount(t.requests) : ""} />
        <StatCard label="成功率" loading={loading && !data} value={formatRate(t?.success_rate)} />
        <StatCard label="Token" loading={loading && !data} value={t ? formatCount(t.tokens.total) : ""} />
        <StatCard label="缓存命中率" loading={loading && !data} value={formatRate(t?.tokens.hit_rate, 1)} />
        <StatCard label="最近使用" loading={loading && !data} value={<span className="text-lg">{formatTime(last)}</span>} />
      </div>
      <TrendChart title="趋势" series={data?.series.rows.map((r) => ({ from: r.key, counts: r.counts, performance: r.performance })) ?? []} range={range} loading={loading} />
      <DistributionCard breakdown={data ? { key: data.byKey, model: data.byModel } : null} only={keyAndModel} />
      <RankingTable title="密钥排行" stats={data?.byKey ?? null} previous={null} />
    </>
  )
}
