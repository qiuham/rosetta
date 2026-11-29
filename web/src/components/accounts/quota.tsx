import { TicketIcon } from "lucide-react"

import { BalanceRow } from "@/components/accounts/balance"
import { cardsView } from "@/components/accounts/model"
import { UsageBar } from "@/components/usage-bar"
import { usageOf, type Account, type UsageWindow } from "@/api/client"
import { formatShort } from "@/lib/format"

/** 最晚的看到时刻（卡片上悬停显示“11-26 10:02 更新”）。 */
function latest(us: UsageWindow[]) {
  return us.reduce<string | null>((m, u) => (u.seen_at && (!m || u.seen_at > m) ? u.seen_at : m), null)
}

/** 卡片统计行里的重置卡一项：票据图标 + “4 · 3d14h”，悬停看完整的话。没有卡不显示（用户 11-27 定：图标加数字，别写长句）。 */
export function CardsStat({ account: a }: { account: Account }) {
  const v = cardsView(a)
  if (!v) return null
  return (
    <span className="inline-flex items-center gap-1.5 leading-4 whitespace-nowrap" title={v.title} aria-label={v.title} data-slot="cards">
      <TicketIcon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
      <span className="font-medium tabular-nums">{v.text}</span>
    </span>
  )
}

/**
 * 号卡片上的额度（v2-quota）：三家一样，只画 5 小时、每周两行用量条，行和行的条左右对齐（UsageBar 的固定网格）。
 *   - 管整个号的窗口（Claude、ChatGPT 登录号）：直接用号的这两个窗口。登录的号还没查到额度时也画这两行，条是空的、百分比写 —。
 *   - 管一组模型的窗口（Google 号查额度拿到的）：只用 Gemini 那一组（usageOf），不写组名，
 *     别的组和每个模型的额度都不显示（用户 11-29 定：Antigravity 号只显示 Gemini，和别家一样精简的两行）。
 *   - API 密钥的号：有余额查询的写余额（BalanceRow，v4-billing），没有的写“按量计费”。
 *   - 框最低高度定成两行额度（3.875rem = 两行 1.25rem + 行距 0.375rem + 上下各 0.5rem）：只有一行余额的框和 5h、7d 的框一样高，
 *     一排卡片对齐（用户 11-29 提）。
 * 例：[5h] ▇▁▁ 25% 3h20m / [7d] ▁▁▁ 10% 4d2h。
 */
export function QuotaBlock({ account: a }: { account: Account }) {
  const seen = latest(a.usage)
  if (a.auth === "apikey" && !a.usage.length) {
    return (
      <div className="flex min-h-[3.875rem] flex-col justify-center gap-1.5 rounded-md bg-muted/50 px-3 py-2" data-slot="quota">
        {a.balance_query ? <BalanceRow account={a} /> : <span className="text-xs text-muted-foreground">按量计费</span>}
      </div>
    )
  }
  return (
    <div className="flex min-h-[3.875rem] flex-col justify-center gap-1.5 rounded-md bg-muted/50 px-3 py-2" data-slot="quota"
      title={seen ? `${formatShort(seen)} 更新` : undefined}>
      <UsageBar minutes={300} usage={usageOf(a, 300)} fill />
      <UsageBar minutes={10080} usage={usageOf(a, 10080)} fill />
    </div>
  )
}

