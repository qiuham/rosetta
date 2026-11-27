import type { Account } from "@/api/client"
import { balanceView } from "@/components/accounts/model"
import { Badge } from "@/components/ui/badge"
import { formatShort } from "@/lib/format"
import { cn } from "@/lib/utils"

/**
 * 卡片上的计费块（API key 号原来写“按量计费”的地方）：左边“余额”小标签和带币种的余额，右边查询时刻；没查过写“未查询”。
 * 样子同额度行（UsageBar）：灰底小标签、数字等宽。例：[余额] ¥ 23.50 ········ 11-27 10:02。
 */
export function BalanceRow({ account: a }: { account: Account }) {
  const b = balanceView(a)
  if (!b) return null
  return (
    <div className="grid grid-cols-[3rem_minmax(0,1fr)_auto] items-center gap-x-2 text-xs" data-slot="balance">
      <Badge variant="secondary" className="w-full justify-center rounded px-1 text-[11px] text-muted-foreground">余额</Badge>
      <span className="flex min-w-0 items-baseline gap-2">
        <span className={cn("text-sm font-semibold tabular-nums", b.tone)} data-slot="balance-value">{b.text}</span>
        {b.word ? <span className={cn("truncate", b.tone)}>{b.word}</span> : null}
      </span>
      <span className="text-right text-muted-foreground tabular-nums" title={b.at ? "余额查询时间" : undefined}>{b.at ? formatShort(b.at) : "未查询"}</span>
    </div>
  )
}

/** 列表的“余额”一格：带币种的余额，偏低黄、不足红；悬停看查询时刻。没有余额查询的号写 —。 */
export function BalanceCell({ account: a }: { account: Account }) {
  const b = balanceView(a)
  if (!b) return <span className="text-xs text-muted-foreground">—</span>
  return (
    <span className={cn("text-xs font-medium tabular-nums", b.tone)} data-slot="balance-value" title={b.at ? `${formatShort(b.at)} 查询${b.word ? ` · ${b.word}` : ""}` : "未查询"}>
      {b.text}
    </span>
  )
}
