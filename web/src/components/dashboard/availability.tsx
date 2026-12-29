import * as React from "react"
import { ChevronRightIcon } from "lucide-react"
import { Tooltip as TooltipPrimitive } from "@base-ui/react/tooltip"

import { Segmented } from "@/components/segmented"
import { PlatformTag } from "@/components/platform-tag"
import { Card, CardAction, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { api, type AvailabilitySlot } from "@/api/client"
import { useLoad } from "@/hooks/use-load"
import { formatCount, formatDay, formatHourSpan, formatRate } from "@/lib/format"
import { cn } from "@/lib/utils"

/** 颜色（plan-web-v2 10.5）：≥99% 绿，95% 到 99% 黄，< 95% 红，没数据灰；样本少于 10 次时变浅。 */
function slotClass(s: AvailabilitySlot) {
  const base = s.level === "ok" ? "bg-success" : s.level === "degraded" ? "bg-warning" : s.level === "down" ? "bg-destructive" : "bg-muted"
  return cn(base, s.level !== "none" && s.counted < 10 && "opacity-40")
}

/**
 * 一行竖条。悬停一根时显示当天（或那一小时）的明细。
 * 明细用 base-ui 的 Tooltip 画在页面最外层（Portal）：画在卡片里会被卡片的 overflow-hidden 裁掉，靠边时也能自己换方向。
 */
export function Bars({ slots, span, className = "h-8" }: { slots: AvailabilitySlot[]; span: "90d" | "24h"; className?: string }) {
  const handle = React.useMemo(() => TooltipPrimitive.createHandle<number>(), [])
  const [hover, setHover] = React.useState<number | null>(null)
  return (
    <div className="min-w-0 flex-1 basis-full md:basis-0" onMouseLeave={() => setHover(null)}>
      <div className={cn("flex items-stretch gap-px md:gap-[2px]", className)}>
        {slots.map((x, i) => (
          <TooltipPrimitive.Trigger key={i} handle={handle} payload={i} delay={0} closeDelay={0} render={<div />} onMouseEnter={() => setHover(i)}
            className={cn("min-w-px flex-1 rounded-[1px] transition-opacity md:min-w-[2px] md:rounded-[2px]", slotClass(x), hover !== null && hover !== i && "opacity-60")} />
        ))}
      </div>
      <TooltipPrimitive.Root handle={handle}>
        {({ payload }) => {
          const s = payload === undefined ? null : slots[payload]
          return s ? (
            <TooltipPrimitive.Portal>
              <TooltipPrimitive.Positioner side="top" sideOffset={8} collisionPadding={8} className="isolate z-50">
                <TooltipPrimitive.Popup className="pointer-events-none w-56 rounded-lg bg-popover p-3 text-xs text-popover-foreground shadow-md ring-1 ring-foreground/10">
                  <SlotDetail s={s} span={span} />
                </TooltipPrimitive.Popup>
              </TooltipPrimitive.Positioner>
            </TooltipPrimitive.Portal>
          ) : null
        }}
      </TooltipPrimitive.Root>
    </div>
  )
}

function SlotDetail({ s, span }: { s: AvailabilitySlot; span: "90d" | "24h" }) {
  return (
    <>
      <div className="mb-1.5 font-medium">{span === "90d" ? formatDay(s.from) : formatHourSpan(s.from)}</div>
      {s.level === "none" ? <div className="text-muted-foreground">暂无请求</div> : (
        <div className="grid grid-cols-[auto_1fr] gap-x-3 gap-y-0.5 tabular-nums">
          <span className="text-muted-foreground">可用率</span><span>{formatRate(s.rate)}{s.counted < 10 ? " · 样本不足" : ""}</span>
          <span className="text-muted-foreground">请求数</span><span>{formatCount(s.counted)}</span>
          <span className="text-muted-foreground">额度用完</span><span>{s.quota}</span>
          <span className="text-muted-foreground">客户端断开</span><span>{s.client_gone}</span>
        </div>
      )}
      {s.top_errors.length ? (
        <div className="mt-2 border-t pt-2">
          <div className="mb-0.5 text-muted-foreground">主要错误</div>
          {s.top_errors.map((e) => <div key={e.code} className="flex justify-between font-mono"><span>{e.code}</span><span>{e.count}</span></div>)}
        </div>
      ) : null}
    </>
  )
}

/** 点开一个平台：它这段时间用过的每个模型一行。 */
function ModelRows({ platform, span }: { platform: string; span: "90d" | "24h" }) {
  const load = React.useCallback(() => api.availability(span, platform), [span, platform])
  const { data } = useLoad(load)
  const models = data?.rows[0]?.models
  if (!models) return <Skeleton className="ml-8 h-8" />
  return (
    <>
      {models.map((m) => (
        <div key={m.model} className="flex flex-wrap items-center gap-x-3 gap-y-1.5 pl-6 md:flex-nowrap md:pl-8">
          <span className="min-w-0 shrink truncate font-mono text-xs text-muted-foreground md:w-36 md:shrink-0" title={m.model}>{m.model}</span>
          <span className="ml-auto w-16 shrink-0 text-right font-mono text-xs tabular-nums md:order-last">{formatRate(m.rate)}</span>
          <Bars slots={m.slots} span={span} />
        </div>
      ))}
    </>
  )
}

/**
 * 可用性状态条（plan-web-v2 10.5，照公开状态页）：每个平台一行（标签是平台图标 + 平台名，用户 11-27 定），90 根竖条一天一根（能切成 24 小时），
 * 右边是整段的可用率；点一行展开成每个模型一行。只用真实流量统计，不发探测请求。
 */
export function AvailabilityBoard({ title }: { title: string }) {
  const [span, setSpan] = React.useState<"90d" | "24h">("90d")
  const [open, setOpen] = React.useState<Record<string, boolean>>({})
  const load = React.useCallback(() => api.availability(span), [span])
  const { data, loading } = useLoad(load)
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        <CardDescription className="flex flex-wrap items-center gap-3 text-xs">
          <Legend className="bg-success" label="≥ 99%" />
          <Legend className="bg-warning" label="95%–99%" />
          <Legend className="bg-destructive" label="< 95%" />
          <Legend className="bg-muted" label="暂无数据" />
        </CardDescription>
        <CardAction>
          <Segmented label="时间范围" value={span} onChange={setSpan} options={[{ value: "90d", label: "90d" }, { value: "24h", label: "24h" }]} />
        </CardAction>
      </CardHeader>
      <CardContent>
      {loading && !data ? <Skeleton className="h-32 w-full" /> : (
        <div className="flex flex-col gap-3">
          {data?.rows.map((r) => (
            <React.Fragment key={r.platform}>
              <button type="button" onClick={() => setOpen((o) => ({ ...o, [r.platform]: !o[r.platform] }))}
                className="flex flex-wrap items-center gap-x-3 gap-y-2 text-left md:flex-nowrap" aria-expanded={!!open[r.platform]}>
                <span className="flex shrink-0 items-center gap-1.5 md:w-44">
                  <ChevronRightIcon className={cn("size-4 shrink-0 text-muted-foreground transition-transform", open[r.platform] && "rotate-90")} />
                  <PlatformTag platform={r.platform} />
                </span>
                <span className="ml-auto w-16 shrink-0 text-right font-mono text-sm font-medium tabular-nums md:order-last">{formatRate(r.rate)}</span>
                <Bars slots={r.slots} span={span} />
              </button>
              {open[r.platform] ? <ModelRows platform={r.platform} span={span} /> : null}
            </React.Fragment>
          ))}
          <div className="flex justify-between text-[11px] text-muted-foreground md:pl-[11.75rem]">
            <span>{span === "90d" ? "90 天前" : "24 小时前"}</span>
            <span className="md:pr-[4.75rem]">{span === "90d" ? "今天" : "现在"}</span>
          </div>
        </div>
      )}
      </CardContent>
    </Card>
  )
}

function Legend({ className, label }: { className: string; label: string }) {
  return <span className="inline-flex items-center gap-1.5"><span className={cn("size-2.5 rounded-[2px]", className)} />{label}</span>
}
