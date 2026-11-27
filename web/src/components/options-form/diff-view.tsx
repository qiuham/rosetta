import * as React from "react"
import { GitCompareIcon } from "lucide-react"

import { hunks, lineDiff, listDiff, tableDiff, tableRows, type Line } from "@/components/options-form/diff"
import { brief, diffShape, durationText, isMap, kindOf, type JSONSchema } from "@/components/options-form/schema"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { cn } from "@/lib/utils"

const addCls = "bg-green-500/15 text-green-800 dark:text-green-300"
const delCls = "bg-red-500/15 text-red-700 dark:text-red-300"

const show = (v: unknown) => (v === undefined || v === null || v === "" ? "—" : typeof v === "object" ? JSON.stringify(v) : String(v))

/** 长文本：按行，删掉的红底、加上的绿底；只显示改动附近 3 行，“展开全文”看全部。 */
function TextDiff({ before, after }: { before: string; after: string }) {
  const [all, setAll] = React.useState(false)
  const lines = React.useMemo(() => lineDiff(before, after), [before, after])
  const hs = React.useMemo(() => hunks(lines), [lines])
  const row = (l: Line, i: number) => (
    <div key={i} className={cn("grid grid-cols-[2.5rem_2.5rem_1rem_1fr] px-2", l.op === "add" && addCls, l.op === "del" && delCls)} data-diff-line={l.op}>
      <span className="text-muted-foreground/70 tabular-nums select-none">{l.a ?? ""}</span>
      <span className="text-muted-foreground/70 tabular-nums select-none">{l.b ?? ""}</span>
      <span className="select-none">{l.op === "add" ? "+" : l.op === "del" ? "-" : " "}</span>
      <span className="break-all whitespace-pre-wrap">{l.text || " "}</span>
    </div>
  )
  const folded = hs.some((h) => h.hidden > 0)
  return (
    <div className="grid gap-1.5">
      <div className="max-h-[50svh] overflow-auto rounded-md border bg-muted/20 py-1 font-mono text-xs" aria-label="差异" data-diff="text">
        {all ? lines.map(row) : hs.map((h, k) => (
          <React.Fragment key={k}>
            {h.hidden ? <div className="px-2 py-0.5 text-muted-foreground select-none">⋯ {h.hidden} 行未改动</div> : null}
            {h.lines.map((l, i) => row(l, k * 100000 + i))}
          </React.Fragment>
        ))}
      </div>
      {folded || all ? (
        <Button type="button" variant="ghost" size="xs" className="justify-self-start" onClick={() => setAll(!all)}>{all ? "只看改动" : "展开全文"}</Button>
      ) : null}
    </div>
  )
}

/** 列表：加了、删了、挪了位置。 */
function ListView({ before, after }: { before: unknown[]; after: unknown[] }) {
  const d = listDiff(before, after)
  return (
    <ul className="grid gap-0.5 rounded-md border bg-muted/20 p-1 font-mono text-xs" aria-label="差异" data-diff="list">
      {d.added.map((x) => <li key={`a${x}`} className={cn("rounded px-2 py-0.5", addCls)}>+ {x}</li>)}
      {d.removed.map((x) => <li key={`d${x}`} className={cn("rounded px-2 py-0.5", delCls)}>- {x}</li>)}
      {d.moved.map((m) => <li key={`m${m.item}`} className="rounded px-2 py-0.5">↕ {m.item}<span className="font-sans text-muted-foreground"> 从第 {m.from} 挪到第 {m.to}</span></li>)}
    </ul>
  )
}

/** 表格：新增、删除、改了哪一格（改前 → 改后）。 */
function TableView({ before, after, keys, cols }: { before: unknown; after: unknown; keys?: string[]; cols?: Record<string, JSONSchema> }) {
  const rows = tableDiff(tableRows(before, keys), tableRows(after, keys))
  // 列名、枚举值写成中文（例：signal: cooldown → 处理方式：冷却）；认行的几格已经写在行头，不再重复。
  const title = (k: string) => cols?.[k]?.title ?? k
  const val = (k: string, v: unknown) => {
    const c = cols?.[k]
    const i = c?.enum?.indexOf(v) ?? -1
    if (i >= 0 && c?.["x-enum-titles"]?.[i]) return c["x-enum-titles"][i]
    if (c?.["x-unit"] === "秒" && typeof v === "number") return durationText(v)
    return show(v)
  }
  const cells = (r: Record<string, unknown>) => Object.entries(r)
    .filter(([k, v]) => !keys?.includes(k) && v !== undefined && v !== "" && v !== 0 && v !== false)
    .map(([k, v]) => (k === "value" ? `→ ${show(v)}` : `${title(k)}：${val(k, v)}`)).join("，")
  return (
    <ul className="grid gap-0.5 rounded-md border bg-muted/20 p-1 font-mono text-xs" aria-label="差异" data-diff="table">
      {rows.map((r) => (
        <li key={`${r.op}${r.key}`} className={cn("rounded px-2 py-0.5 break-all", r.op === "add" && addCls, r.op === "del" && delCls)} data-diff-row={r.op}>
          <span className="font-medium">{r.op === "add" ? "+ " : r.op === "del" ? "- " : "~ "}{r.key}</span>
          {r.op === "change"
            ? r.cells.map((c) => <div key={c.col} className="pl-4">{c.col === "value" ? "" : `${title(c.col)}：`}<span className="text-red-700 line-through dark:text-red-300">{val(c.col, c.before)}</span> → <span className="text-green-800 dark:text-green-300">{val(c.col, c.after)}</span></div>)
            : <span className="pl-2">{cells(r.row)}</span>}
        </li>
      ))}
    </ul>
  )
}

const asText = (v: unknown) => (Array.isArray(v) ? v.join("\n\n") : typeof v === "string" ? v : v === undefined || v === null ? "" : String(v))

/** 单个值写成人看的：枚举写中文（例 upstream → 转发），时长写成分钟、小时。 */
function valueText(s: JSONSchema, v: unknown) {
  const i = s.enum?.indexOf(v) ?? -1
  if (i >= 0 && s["x-enum-titles"]?.[i]) return s["x-enum-titles"][i]
  if (s["x-unit"] === "秒" && typeof v === "number" && v > 0) return durationText(v)
  return brief(v)
}

/** 一项的对比：按这一项的类型选样子（长文本、列表、表格、单个值）。before、after 是生效的值。 */
export function DiffView({ schema, before, after }: { schema: JSONSchema; before: unknown; after: unknown }) {
  const shape = diffShape(kindOf(schema))
  if (schema["x-secret"]) return <p className="text-xs text-muted-foreground">已修改</p>
  switch (shape) {
    case "text": return <TextDiff before={asText(before)} after={asText(after)} />
    case "list": return <ListView before={Array.isArray(before) ? before : []} after={Array.isArray(after) ? after : []} />
    case "table": {
      const b = isMap(before) || Array.isArray(before) ? before : {}
      const a = isMap(after) || Array.isArray(after) ? after : {}
      const row = schema.items ?? (isMap(schema.additionalProperties) ? schema.additionalProperties : undefined)
      return <TableView before={b} after={a} keys={schema["x-row-keys"]} cols={row?.properties} />
    }
  }
  return (
    <p className="font-mono text-xs" data-diff="value">
      <span className="text-red-700 line-through dark:text-red-300">{valueText(schema, before)}</span> → <span className="text-green-800 dark:text-green-300">{valueText(schema, after)}</span>
    </p>
  )
}

/** “对比官方”小按钮（只看，不改值）：打开对话框，显示官方默认 → 当前生效的值。 */
export function CompareButton({ schema, title, base, current }: { schema: JSONSchema; title: string; base: unknown; current: unknown }) {
  const [open, setOpen] = React.useState(false)
  const same = JSON.stringify(base ?? null) === JSON.stringify(current ?? null)
  return (
    <>
      <Button type="button" variant="ghost" size="xs" className="text-muted-foreground" aria-label={`${title} 对比官方`} onClick={() => setOpen(true)}>
        <GitCompareIcon data-icon="inline-start" />对比官方
      </Button>
      {open ? (
        <Dialog open={open} onOpenChange={setOpen}>
          <DialogContent className="sm:max-w-3xl">
            <DialogHeader><DialogTitle>{title}</DialogTitle></DialogHeader>
            {same ? <p className="text-sm text-muted-foreground">与官方相同</p> : <DiffView schema={schema} before={base} after={current} />}
          </DialogContent>
        </Dialog>
      ) : null}
    </>
  )
}
