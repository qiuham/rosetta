import { formatLeft, formatShort, windowName } from "@/lib/format"
import type { UsageWindow } from "@/api/client"
import { Badge } from "@/components/ui/badge"
import { Progress } from "@/components/ui/progress"
import { usageBarClass, usageLevel, usageTextClass, windowTone } from "@/lib/billing"
import { cn } from "@/lib/utils"

/**
 * 额度行的固定网格：标签 3rem、条、百分比 2.5rem、重置时间 3.5rem。条的起点、终点每行一样，
 * 没有数据的行条照样占满（空条），百分比写 —。照 sub2api UsageProgressBar.vue（标签定宽 44px、百分比定宽 32px）。
 * fill：卡片里条占满剩下的宽度；不给时条定宽 4rem（列表里用）。
 */
const usageGrid = (fill: boolean) =>
  cn("grid items-center gap-x-2 text-xs", fill ? "grid-cols-[3rem_minmax(2.5rem,1fr)_2.5rem_3.5rem]" : "grid-cols-[3rem_4rem_2.5rem_3.5rem]")

/**
 * 一个额度窗口一行：窗口名、条、百分比、多久后重置（短写法 2d13h，悬停看重置时刻）。
 * 例：[5 小时] ▇▇▁▁▁ 12%  2h13m；没看到过这个窗口：[5 小时] ▁▁▁▁▁ —。颜色按已用的四档（lib/billing.ts）：绿、黄、红、深红。
 */
export function UsageBar({ minutes, usage, fill = false, kind }: { minutes: number; usage?: UsageWindow; fill?: boolean; kind?: string }) {
  const percent = usage ? Math.max(0, Math.min(100, usage.used_percent)) : 0
  const level = usageLevel(percent)
  const name = windowName(minutes, kind)
  const left = usage?.reset_at ? (formatLeft(usage.reset_at) ?? "已重置") : ""
  return (
    <div className={usageGrid(fill)} data-slot="usage-row" title={usage?.reset_at ? `${formatShort(usage.reset_at)} 重置` : undefined}>
      <Badge variant="secondary" className={cn("w-full justify-center rounded px-1 text-[11px]", windowTone(minutes, kind).badge)}>{name}</Badge>
      <Progress value={percent} aria-label={name}
        className={cn("min-w-0 [&_[data-slot=progress-track]]:h-1.5 [&_[data-slot=progress-track]]:bg-foreground/10", usageBarClass[level])} />
      <span className={cn("text-right font-medium tabular-nums", usage ? usageTextClass[level] : "text-muted-foreground")}>
        {usage ? `${Math.round(usage.used_percent)}%` : "—"}
      </span>
      <span className="truncate text-right text-muted-foreground tabular-nums">{left}</span>
    </div>
  )
}

/**
 * 列表里的紧凑写法（11-29，照 sub2api 账号列表的用量格）：一个窗口一小行，窗口名不加底色、条短而细、字小。
 * 例：5h ▇▁▁ 23% 2h13m。没看到过这个窗口：条是空的，百分比写 —。
 */
export function UsageMini({ minutes, usage, kind }: { minutes: number; usage?: UsageWindow; kind?: string }) {
  const percent = usage ? Math.max(0, Math.min(100, usage.used_percent)) : 0
  const level = usageLevel(percent)
  const name = windowName(minutes, kind)
  const left = usage?.reset_at ? (formatLeft(usage.reset_at) ?? "已重置") : ""
  return (
    <div className="grid grid-cols-[2rem_3rem_2rem_3rem] items-center gap-x-1.5 text-[11px] leading-4" data-slot="usage-mini"
      title={usage?.reset_at ? `${formatShort(usage.reset_at)} 重置` : undefined}>
      <span className={cn("font-medium", windowTone(minutes, kind).text)}>{name}</span>
      <Progress value={percent} aria-label={name}
        className={cn("min-w-0 [&_[data-slot=progress-track]]:h-1 [&_[data-slot=progress-track]]:bg-foreground/10", usageBarClass[level])} />
      <span className={cn("text-right tabular-nums", usage ? usageTextClass[level] : "text-muted-foreground")}>
        {usage ? `${Math.round(usage.used_percent)}%` : "—"}
      </span>
      <span className="truncate text-muted-foreground tabular-nums">{left}</span>
    </div>
  )
}
