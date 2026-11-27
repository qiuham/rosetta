import * as React from "react"
import { CheckIcon, CopyIcon } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import { cn } from "@/lib/utils"

/**
 * Plugin ID 一行（用户 11-27 定：编号单独一行、叫 Plugin ID）：等宽的编号，右边复制按钮。
 * 插件卡片、插件列表、插件详情、添加账号选插件、账号设置都用它。例：Plugin ID p_fb3547 [复制]。
 * copy 为假时不带复制按钮（放在整张可点的卡片里时：按钮里不能再套按钮）。
 */
export function PluginID({ id, copy: canCopy = true, className }: { id: string; copy?: boolean; className?: string }) {
  const [done, setDone] = React.useState(false)
  const copy = async (e: React.MouseEvent) => {
    e.stopPropagation()
    e.preventDefault()
    try {
      await navigator.clipboard.writeText(id)
      setDone(true)
      toast.success("已复制")
      window.setTimeout(() => setDone(false), 1500)
    } catch {
      toast.error("复制失败")
    }
  }
  return (
    <span className={cn("inline-flex min-w-0 items-center gap-1.5 text-xs text-muted-foreground", className)} data-plugin-id={id}>
      <span className="shrink-0">Plugin ID</span>
      <code className="truncate rounded bg-muted px-1.5 py-0.5 font-mono text-foreground/80">{id}</code>
      {canCopy ? (
        <Button variant="ghost" size="icon-xs" aria-label={`复制 Plugin ID ${id}`} onClick={(e) => void copy(e)}>
          {done ? <CheckIcon /> : <CopyIcon />}
        </Button>
      ) : null}
    </span>
  )
}
