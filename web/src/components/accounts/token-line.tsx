import * as React from "react"

import { ErrorLine } from "@/components/error-line"
import type { Account } from "@/api/client"
import { inferenceKind } from "@/components/accounts/model"
import { formatHour, formatLeft, formatShort } from "@/lib/format"

/** 时刻：今天的写 10:02，别的天写 11-25 10:02（北京时间）。 */
function when(value: string, now: number) {
  return formatShort(value).slice(0, 5) === formatShort(new Date(now).toISOString()).slice(0, 5) ? formatHour(value) : formatShort(value)
}

/**
 * 号卡片上令牌的一行（v2-refresh）。只有登录的号有：
 * 正常：“令牌 3h12m 后过期 · 10:02 已刷新”（时长短写法同额度重置，lib/format formatLeft）；刷新没成、稍后再刷：“刷新令牌失败：连不上服务 · 10:05 重试”；
 * 要重新授权：“刷新令牌失败：令牌无效 · 需要重新授权”（“重新授权”在“更多”菜单里）。失败的原文点“详情”看。
 */
export function TokenLine({ account: a }: { account: Account }) {
  const [now, setNow] = React.useState(() => Date.now())
  React.useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 60_000)
    return () => clearInterval(t)
  }, [])
  if (inferenceKind(a) === "apikey") return null
  if (a.credential_state !== "ok") {
    const raw = a.refresh_error || (a.credential_state === "relogin" ? "授权已撤销" : "原因未知")
    return (
      <div data-slot="token-line">
        <ErrorLine what="刷新令牌失败" raw={raw} className="text-destructive"><span>需要重新授权</span></ErrorLine>
      </div>
    )
  }
  if (a.refresh_error) {
    return (
      <div data-slot="token-line">
        <ErrorLine what="刷新令牌失败" raw={a.refresh_error} className="text-amber-600 dark:text-amber-400">
          {a.next_refresh_at ? <span>{when(a.next_refresh_at, now)} 重试</span> : null}
        </ErrorLine>
      </div>
    )
  }
  const left = a.expires_at ? formatLeft(a.expires_at, now) : undefined
  let text = left === undefined ? "过期时间未知" : left === null ? "令牌已过期" : `令牌 ${left} 后过期`
  if (a.refreshed_at) text += ` · ${when(a.refreshed_at, now)} 已刷新`
  return <p data-slot="token-line" className="text-xs text-muted-foreground">{text}</p>
}
