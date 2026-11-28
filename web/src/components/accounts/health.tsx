import * as React from "react"

import { Bars } from "@/components/dashboard/availability"
import { api, type Availability } from "@/api/client"
import { formatCount, formatRate } from "@/lib/format"

/**
 * 号卡片上的“请求”（11-29，照 CPA 管理网页账号卡片的 health 一块：成功、失败数，下面一排状态条）：最近 24 小时，一根一小时，
 * 颜色和悬停明细同仪表盘的可用性。数一次要 /availability?span=24h&by=account，所有号的卡片共用；30 秒内再要用同一份，查失败时不显示。
 */
type Row = NonNullable<Availability["accounts"]>[number]

let cache: { at: number; p: Promise<Map<string, Row>> } | null = null

function load() {
  const now = Date.now()
  if (!cache || now - cache.at > 30_000) {
    const p = api.availability("24h", undefined, "account")
      .then((a) => new Map((a.accounts ?? []).map((r) => [r.account, r])))
      .catch(() => new Map<string, Row>())
    cache = { at: now, p }
  }
  return cache.p
}

function useHealth(id: string) {
  const [r, setR] = React.useState<Row | undefined>(undefined)
  React.useEffect(() => {
    let live = true
    void load().then((m) => { if (live) setR(m.get(id)) })
    return () => { live = false }
  }, [id])
  return r
}

/** 例：请求 · 24h  成功 38  失败 12  可用率 76.0%，下面 24 根竖条。没取到时不显示。 */
export function AccountHealth({ id }: { id: string }) {
  const r = useHealth(id)
  if (!r) return null
  return (
    <div className="flex flex-col gap-1.5" data-slot="health">
      <div className="flex items-center gap-3 text-xs leading-4">
        <span className="text-muted-foreground">请求 · 24h</span>
        <span className="tabular-nums" title="成功"><span className="text-success">成功</span> {formatCount(r.ok)}</span>
        <span className="tabular-nums" title="失败"><span className={r.failed ? "text-destructive" : "text-muted-foreground"}>失败</span> {formatCount(r.failed)}</span>
        <span className="ml-auto text-muted-foreground tabular-nums">{r.rate === null ? "—" : formatRate(r.rate)}</span>
      </div>
      <Bars slots={r.slots} span="24h" className="h-4" />
    </div>
  )
}
