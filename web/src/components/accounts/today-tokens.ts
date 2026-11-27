import * as React from "react"

import { api, type Tokens } from "@/api/client"

/**
 * 每个号今天（北京时间 0 点起）的 token、缓存命中率和最近一次请求的时刻：一次要 /stats?by=account&range=today，
 * 所有号的卡片、列表行共用这一次。30 秒内再要用同一份；查失败时当作没有（不显示，不打断账号页）。
 */
export type Today = { tokens: Tokens; last: string | null }

let cache: { at: number; p: Promise<Map<string, Today>> } | null = null

function load() {
  const now = Date.now()
  if (!cache || now - cache.at > 30_000) {
    const p = api.stats({ range: "today", by: "account", limit: 1000 })
      .then((s) => new Map(s.rows.map((r) => [r.key, { tokens: r.counts.tokens, last: r.last_used_at }])))
      .catch(() => new Map<string, Today>())
    cache = { at: now, p }
  }
  return cache.p
}

/** 号 id 今天的 token 和最近一次请求；还没取到或今天没有请求时 undefined。 */
export function useToday(id: string) {
  const [t, setT] = React.useState<Today | undefined>(undefined)
  React.useEffect(() => {
    let live = true
    void load().then((m) => { if (live) setT(m.get(id)) })
    return () => { live = false }
  }, [id])
  return t
}

/** 号 id 今天的 token；还没取到或今天没有请求时 undefined。 */
export function useTodayTokens(id: string) {
  return useToday(id)?.tokens
}
