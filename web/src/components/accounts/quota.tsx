import { ChevronRightIcon, TicketIcon } from "lucide-react"

import { BalanceRow } from "@/components/accounts/balance"
import { cardsView } from "@/components/accounts/model"
import { UsageBar } from "@/components/usage-bar"
import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { usageOf, type Account, type UsageWindow } from "@/api/client"
import { formatLeft, formatShort } from "@/lib/format"
import { usageLevel, usageTextClass } from "@/lib/billing"
import { cn } from "@/lib/utils"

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
 * 号卡片上的额度（v2-quota）：三家一样画用量条，每个窗口一行，行和行的条左右对齐（UsageBar 的固定网格）。
 *   - 管整个号的窗口（Claude、ChatGPT 登录号）：5 小时、每周两行。登录的号还没查到额度时也画这两行，条是空的、百分比写 —。
 *   - 管一组模型的窗口（Google 号查额度拿到的）：外面只画主组（组名带 Gemini 的；没有就第一组），写组名，下面按窗口长度一行一行
 *     （用户 11-29 定：Antigravity 号外面只显示 Gemini 的 5h、7d，别的收起来）。
 *   - 别的组和不知道窗口长度的（Google 号拉清单时顺路读到的每个模型）：收起来，“更多 · 1 组 · 40 个模型”，点开先是别的组，再一行一个模型。
 *   - API 密钥的号：有余额查询的写余额（BalanceRow，v4-billing），没有的写“按量计费”。
 *   - 框最低高度定成两行额度（3.875rem = 两行 1.25rem + 行距 0.375rem + 上下各 0.5rem）：只有一行余额的框和 5h、7d 的框一样高，
 *     一排卡片对齐（用户 11-29 提）。
 * 例：[5 小时] ▇▁▁ 25% 3h20m / [每周] ▁▁▁ 10% 4d2h；按模型 · 40 个。
 */
export function QuotaBlock({ account: a }: { account: Account }) {
  const own = a.usage.filter((u) => !u.scope)
  const groups = new Map<string, UsageWindow[]>()
  for (const u of a.usage) {
    if (u.scope && u.window_minutes > 0) groups.set(u.scope, [...(groups.get(u.scope) ?? []), u])
  }
  const all = [...groups]
  const main = all.find(([scope]) => /gemini/i.test(scope)) ?? all[0]
  const rest = all.filter((g) => g !== main)
  const models = a.usage.filter((u) => u.scope && u.window_minutes === 0).sort((x, y) => y.used_percent - x.used_percent)
  const more = [rest.length ? `${rest.length} 组` : "", models.length ? `${models.length} 个模型` : ""].filter(Boolean).join(" · ")
  const seen = latest(a.usage)
  const oauth = a.auth !== "apikey"
  if (!oauth && !a.usage.length) {
    return (
      <div className="flex min-h-[3.875rem] flex-col justify-center gap-1.5 rounded-md bg-muted/50 px-3 py-2" data-slot="quota">
        {a.balance_query ? <BalanceRow account={a} /> : <span className="text-xs text-muted-foreground">按量计费</span>}
      </div>
    )
  }
  return (
    <div className="flex min-h-[3.875rem] flex-col justify-center gap-1.5 rounded-md bg-muted/50 px-3 py-2" data-slot="quota"
      title={seen ? `${formatShort(seen)} 更新` : undefined}>
      {own.length || !groups.size ? (
        <>
          <UsageBar minutes={300} usage={usageOf(a, 300)} fill />
          <UsageBar minutes={10080} usage={usageOf(a, 10080)} fill />
        </>
      ) : null}
      {main ? <QuotaGroup scope={main[0]} usage={main[1]} /> : null}
      {more ? (
        <Collapsible className="text-xs" data-slot="quota-models">
          <CollapsibleTrigger render={<Button variant="link" size="xs" className="group h-auto p-0 text-xs font-normal text-muted-foreground" />}>
            <ChevronRightIcon data-icon="inline-start" className="transition-transform group-aria-expanded:rotate-90" />更多 · {more}
          </CollapsibleTrigger>
          <CollapsibleContent className="mt-1 flex flex-col gap-1.5">
            {rest.map(([scope, us]) => <QuotaGroup key={scope} scope={scope} usage={us} />)}
            {models.length ? (
            <ul className="flex max-h-40 flex-col gap-0.5 overflow-y-auto">
            {models.map((u) => (
              <li key={u.scope} className="grid grid-cols-[minmax(0,1fr)_2.5rem_3.5rem] items-center gap-x-2" title={u.reset_at ? `${formatShort(u.reset_at)} 重置` : undefined}>
                <span className="truncate font-mono text-[11px]">{u.scope}</span>
                <span className={cn("text-right tabular-nums", usageTextClass[usageLevel(u.used_percent)])}>
                  {Math.round(u.used_percent)}%
                </span>
                <span className="truncate text-right text-muted-foreground tabular-nums">{u.reset_at ? (formatLeft(u.reset_at) ?? "已重置") : ""}</span>
              </li>
            ))}
            </ul>
            ) : null}
          </CollapsibleContent>
        </Collapsible>
      ) : null}
    </div>
  )
}

/** 一组模型的额度：组名，下面按窗口长度一行一行。 */
function QuotaGroup({ scope, usage }: { scope: string; usage: UsageWindow[] }) {
  return (
    <div className="flex min-w-0 flex-col gap-1.5" data-slot="quota-group">
      <span className="truncate text-[11px] font-medium text-muted-foreground">{scope}</span>
      {[...usage].sort((x, y) => x.window_minutes - y.window_minutes).map((u) => (
        <UsageBar key={u.window_minutes} minutes={u.window_minutes} usage={u} fill />
      ))}
    </div>
  )
}
