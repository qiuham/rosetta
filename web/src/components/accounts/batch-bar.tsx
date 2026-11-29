import { ArrowUpDownIcon, GlobeIcon, KeyRoundIcon, PlugZapIcon, PowerIcon, PowerOffIcon, Trash2Icon, XIcon } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Separator } from "@/components/ui/separator"
import { Spinner } from "@/components/ui/spinner"
import type { AccountBatch } from "@/api/client"

/**
 * 批量操作条（照 sub2api 的 AccountBulkActionsBar）：勾选以后从底部浮出。
 * 已选几个、全选当前筛选结果、清空；测试连接、启用（一起撤冷却）、暂停、改优先级、改代理（这两个先问新值）、刷新令牌、删除（删除要确认）。
 */
export function BatchBar({ count, total, busy, onAll, onClear, onAction, onTest }: {
  count: number
  total: number
  busy: boolean
  onAll: () => void
  onClear: () => void
  onAction: (a: AccountBatch["action"]) => void
  /** 测试连接：一个一个测，逐个显示结果（测试对话框）。 */
  onTest: () => void
}) {
  if (count === 0) return null
  return (
    <div data-slot="batch-bar" className="pointer-events-none fixed inset-x-0 bottom-4 z-40 flex justify-center px-4">
      <div className="pointer-events-auto flex flex-wrap items-center gap-1.5 rounded-lg border bg-popover p-2 pl-4 text-sm shadow-lg">
        <span className="font-medium tabular-nums">已选 {count} 个账号</span>
        {count < total ? <Button variant="link" size="sm" onClick={onAll}>全选 {total} 个</Button> : null}
        <Button variant="ghost" size="sm" onClick={onClear}><XIcon data-icon="inline-start" />取消选择</Button>
        <Separator orientation="vertical" className="mx-1 h-5 self-center" />
        {busy ? <Spinner className="mx-2" /> : null}
        <Button variant="ghost" size="sm" disabled={busy} onClick={onTest}><PlugZapIcon data-icon="inline-start" />测试连接</Button>
        <Button variant="ghost" size="sm" disabled={busy} onClick={() => onAction("enable")}><PowerIcon data-icon="inline-start" />启用</Button>
        <Button variant="ghost" size="sm" disabled={busy} onClick={() => onAction("disable")}><PowerOffIcon data-icon="inline-start" />暂停</Button>
        <Button variant="ghost" size="sm" disabled={busy} onClick={() => onAction("priority")}><ArrowUpDownIcon data-icon="inline-start" />修改优先级</Button>
        <Button variant="ghost" size="sm" disabled={busy} onClick={() => onAction("proxy")}><GlobeIcon data-icon="inline-start" />修改代理</Button>
        <Button variant="ghost" size="sm" disabled={busy} onClick={() => onAction("refresh")}><KeyRoundIcon data-icon="inline-start" />刷新令牌</Button>
        <Button variant="destructive" size="sm" disabled={busy} onClick={() => onAction("delete")}><Trash2Icon data-icon="inline-start" />删除</Button>
      </div>
    </div>
  )
}
