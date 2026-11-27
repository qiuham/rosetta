import * as React from "react"

import { Button } from "@/components/ui/button"
import { errorBrief } from "@/lib/errors"
import { cn } from "@/lib/utils"

/**
 * 一行错误：“同步失败：代理连不上”加“详情”。原文收起来：悬停看（title），点“详情”展开。
 * 例：<ErrorLine what="同步失败" raw={a.models_error} />。raw 为空时不画。
 */
export function ErrorLine({ what, raw, status, className, children }: {
  what: string
  raw: string
  /** 上游回的状态码（知道时给），归类用（errorBrief）。 */
  status?: number
  className?: string
  children?: React.ReactNode
}) {
  const [open, setOpen] = React.useState(false)
  if (!raw) return null
  return (
    <div className={cn("grid gap-1 text-xs", className)} data-slot="error-line">
      <p className="flex flex-wrap items-center gap-x-2" title={raw}>
        <span>{what}：{errorBrief(raw, status)}</span>
        <Button type="button" variant="link" size="xs" className="h-auto p-0 text-xs text-current underline opacity-80 hover:opacity-100" aria-expanded={open} onClick={() => setOpen(!open)}>
          {open ? "收起" : "详情"}
        </Button>
        {children}
      </p>
      {open ? <pre className="max-h-40 overflow-auto rounded bg-muted/60 px-2 py-1 font-mono text-[11px] break-all whitespace-pre-wrap text-foreground/80">{raw}</pre> : null}
    </div>
  )
}
