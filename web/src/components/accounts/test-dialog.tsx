import * as React from "react"
import { PlayIcon } from "lucide-react"

import { ErrorLine } from "@/components/error-line"
import { ToneBadge } from "@/components/tone-badge"
import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Item, ItemGroup } from "@/components/ui/item"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { api, type TestResult } from "@/api/client"
import { useGuard } from "@/hooks/use-load"
import { formatCount, formatDuration } from "@/lib/format"
import { cn } from "@/lib/utils"

/** 一个号的测试进度：等待、测试中、有结果、接口出错（不能测、没有这个号）。 */
type Row = { id: string; state: "wait" | "run" } | { id: string; state: "done"; res: TestResult } | { id: string; state: "error"; error: string }

/**
 * 测试连接（POST /accounts/{id}/test）：在号上发一条最小的请求，看通不通。
 * 一个号：能选模型（这个号的清单，默认用清单里第一个）；几个号：一个一个测，各用自己的默认模型，结果逐个出来。
 * 通：绿色，首字耗时、总耗时、token 数、回复片段；不通：红色，状态码、错误原文、这个号会怎么处理。
 * 换一批号时用 key 重建（状态从 ids 起）。
 */
export function TestDialog({ ids, onOpenChange, onDone }: { ids: string[] | null; onOpenChange: (open: boolean) => void; onDone: () => void }) {
  const guard = useGuard()
  const single = ids?.length === 1 ? ids[0] : null
  const [models, setModels] = React.useState<string[]>([])
  const [model, setModel] = React.useState("")
  const [rows, setRows] = React.useState<Row[]>(() => (ids ?? []).map((id) => ({ id, state: "wait" })))
  const [running, setRunning] = React.useState(false)

  React.useEffect(() => {
    if (!single) return
    let live = true
    api.accountModels(single).then((m) => { if (live) setModels(m.models.map((x) => x.slug)) }, () => undefined)
    return () => { live = false }
  }, [single])

  const run = async () => {
    if (!ids) return
    setRunning(true)
    setRows(ids.map((id) => ({ id, state: "wait" })))
    for (const id of ids) {
      setRows((rs) => rs.map((r) => r.id === id ? { id, state: "run" } : r))
      let next: Row
      try {
        next = { id, state: "done", res: await guard(() => api.testAccount(id, single ? model : "")) }
      } catch (err) {
        next = { id, state: "error", error: err instanceof Error ? err.message : String(err) }
      }
      setRows((rs) => rs.map((r) => r.id === id ? next : r))
    }
    setRunning(false)
    onDone()
  }

  const items = [{ value: "", label: "默认" }, ...models.map((m) => ({ value: m, label: m }))]
  return (
    <Dialog open={!!ids?.length} onOpenChange={(o) => { if (!running) onOpenChange(o) }}>
      <DialogContent className="sm:max-w-xl">
        <DialogHeader><DialogTitle>{single ? `测试 ${single}` : `测试 ${ids?.length ?? 0} 个账号`}</DialogTitle></DialogHeader>
        {single ? (
          <Field>
            <FieldLabel htmlFor="test-model">模型</FieldLabel>
            <Select value={model} onValueChange={(v) => setModel(String(v ?? ""))} items={items} disabled={running}>
              <SelectTrigger id="test-model" className="w-full" aria-label="模型"><SelectValue /></SelectTrigger>
              <SelectContent>{items.map((o) => <SelectItem key={o.value || "default"} value={o.value}>{o.label}</SelectItem>)}</SelectContent>
            </Select>
          </Field>
        ) : null}
        <ItemGroup className="max-h-[60vh] gap-2 overflow-y-auto" aria-label="测试结果">
          {rows.map((r) => <ResultRow key={r.id} row={r} showName={!single} />)}
        </ItemGroup>
        <DialogFooter>
          <Button disabled={running} onClick={() => void run()}>
            {running ? <Spinner data-icon="inline-start" /> : <PlayIcon data-icon="inline-start" />}测试连接
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 一个号的结果。一个号时不写名字（标题里有）；还没开始时一个号不占地方。 */
function ResultRow({ row: r, showName }: { row: Row; showName: boolean }) {
  if (r.state === "wait" && !showName) return null
  const ok = r.state === "done" && r.res.ok
  const bad = (r.state === "done" && !r.res.ok) || r.state === "error"
  return (
    <Item variant="outline" role="listitem" data-test-row={r.id} className={cn("grid gap-1.5 px-3 py-2",
      ok && "border-green-600/40 bg-green-500/5", bad && "border-red-600/40 bg-red-500/5")}>
      <div className="flex min-w-0 items-center gap-2">
        {showName ? <span className="min-w-0 truncate font-mono font-medium">{r.id}</span> : null}
        {r.state === "wait" ? <span className="text-xs text-muted-foreground">等待中</span> : null}
        {r.state === "run" ? <span className="flex items-center gap-1.5 text-xs text-muted-foreground"><Spinner />测试中…</span> : null}
        {ok ? <ToneBadge tone="green">测试通过</ToneBadge> : null}
        {bad ? <ToneBadge tone="red">测试失败</ToneBadge> : null}
        {r.state === "done" ? <span className="truncate text-xs text-muted-foreground">{r.res.model}</span> : null}
      </div>
      {r.state === "done" && r.res.ok ? (
        <>
          <p className="text-xs text-muted-foreground tabular-nums">
            {[r.res.first_ms !== null ? `首字 ${formatDuration(r.res.first_ms)}` : "", `耗时 ${formatDuration(r.res.total_ms)}`,
              r.res.tokens ? `${formatCount(r.res.tokens.total)} token` : ""].filter(Boolean).join(" · ")}
          </p>
          {r.res.reply ? <p className="rounded bg-muted/60 px-2 py-1 text-xs break-words whitespace-pre-wrap">{r.res.reply}</p> : null}
        </>
      ) : null}
      {r.state === "done" && !r.res.ok ? (
        <>
          <p className="text-xs text-muted-foreground tabular-nums">状态码 {r.res.status || "无"} · 耗时 {formatDuration(r.res.total_ms)}</p>
          <ErrorLine what="测试失败" raw={r.res.error} status={r.res.status} className="text-red-600 dark:text-red-400" />
          {r.res.action ? <p className="text-xs font-medium">{r.res.action}</p> : null}
        </>
      ) : null}
      {r.state === "error" ? <ErrorLine what="测试失败" raw={r.error} className="text-red-600 dark:text-red-400" /> : null}
    </Item>
  )
}
