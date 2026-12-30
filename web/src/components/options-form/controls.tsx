import * as React from "react"
import { ArrowDownIcon, ArrowRightIcon, ArrowUpIcon, ClipboardPasteIcon, PlusIcon, Undo2Icon, XIcon } from "lucide-react"

import { durationText, enumItems, isMap, ordered, same, type JSONSchema } from "@/components/options-form/schema"
import {
  encodeList, encodeMap, encodeRows, mapState, move, rowState, slotsOfList, slotsOfMap, slotsOfPaste, slotsOfRows, slotState,
  type MapSlot, type Slot, type SlotState,
} from "@/components/options-form/rows"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import { Textarea } from "@/components/ui/textarea"
import { cn } from "@/lib/utils"

/**
 * 设置表单的控件（v5-detail，用户 11-27）。每个控件拿到这一层写的值 own（没写是 undefined）和默认值 parent（上一层生效的值），
 * 交出新的 own。全站一个写法：
 *   - 框里直接放生效的值（真文字，不是占位文字）：和默认一样时字是灰色，改了变正常颜色；清空就回到默认；和默认一样的不写。
 *   - 列表、表格、映射：默认的行也能改、能删、能挪。灰色的行是没动的默认行；删掉的默认行画删除线，能撤销。
 */
export type ControlProps = {
  schema: JSONSchema
  own: unknown
  parent: unknown
  onChange: (v: unknown) => void
  /** 给读屏和端到端脚本用的名字，例“错误处理”。 */
  label: string
  disabled?: boolean
  id?: string
}

/** 灰色：和默认一样。 */
const mutedCls = "text-muted-foreground"

/**
 * 文字框的编辑：没在打字时显示 shown（生效的值）；在打字时显示打的字（清空的那一刻框里是空的，离开后才回到灰色的默认值）。
 */
function useTyping(shown: string) {
  const [typing, setTyping] = React.useState<string | null>(null)
  return {
    text: typing ?? shown,
    onFocus: () => setTyping(shown),
    onBlur: () => setTyping(null),
    set: (t: string) => setTyping(t),
  }
}

const str = (v: unknown) => (v === undefined || v === null ? "" : String(v))

/** 一行字：框里是生效的值；清空回到默认。 */
export function TextInput({ schema, own, parent, onChange, label, disabled, id, className }: ControlProps & { className?: string }) {
  const t = useTyping(str(own ?? parent))
  return (
    <Input id={id} aria-label={label} placeholder={schema.placeholder} className={cn("h-8 font-mono text-xs", own === undefined && mutedCls, className)} disabled={disabled} spellCheck={false}
      value={t.text} onFocus={t.onFocus} onBlur={t.onBlur} data-default={own === undefined || undefined}
      onChange={(e) => {
        t.set(e.target.value)
        onChange(e.target.value === "" || same(e.target.value, parent) ? undefined : e.target.value)
      }} />
  )
}

/** 敏感值只显示后 4 位，例 GOCSPX-…qDAf → ••••••••qDAf。 */
const masked = (v: unknown) => (typeof v === "string" && v ? "••••••••" + v.slice(-4) : "")

/** 敏感值（x-secret）：没在改时只显示后 4 位；点进去显示全文、能改。 */
export function SecretInput({ own, parent, onChange, label, disabled, id }: ControlProps) {
  const t = useTyping(str(own ?? parent))
  const [editing, setEditing] = React.useState(false)
  return (
    <Input id={id} aria-label={label} className={cn("h-8 font-mono text-xs", own === undefined && mutedCls)} disabled={disabled} spellCheck={false} autoComplete="off"
      value={editing ? t.text : masked(own ?? parent)} data-default={own === undefined || undefined}
      onFocus={() => { setEditing(true); t.onFocus() }}
      onBlur={() => { setEditing(false); t.onBlur() }}
      onChange={(e) => {
        t.set(e.target.value)
        onChange(e.target.value === "" || same(e.target.value, parent) ? undefined : e.target.value)
      }} />
  )
}

/** 长文字（含官方原文 x-original）：多行框，框里是生效的值（官方原文灰色），能直接改；清空回到默认。 */
export function LongText({ schema, own, parent, onChange, label, disabled, id }: ControlProps) {
  const t = useTyping(str(own ?? parent))
  const long = !!schema["x-original"] || t.text.length > 400
  return (
    <Textarea id={id} aria-label={label} spellCheck={false} disabled={disabled} value={t.text} data-default={own === undefined || undefined}
      onFocus={t.onFocus} onBlur={t.onBlur}
      className={cn("text-xs", long ? "field-sizing-fixed max-h-96 min-h-24 resize-y font-mono" : "min-h-16", own === undefined && mutedCls)}
      rows={long ? Math.min(16, Math.max(4, t.text.split("\n").length)) : undefined}
      onChange={(e) => {
        t.set(e.target.value)
        onChange(e.target.value === "" || same(e.target.value, parent) ? undefined : e.target.value)
      }} />
  )
}

/** 数：框里是生效的值；清空回到默认。 */
export function NumberInput({ schema, own, parent, onChange, label, disabled, id, className }: ControlProps & { className?: string }) {
  const t = useTyping(typeof (own ?? parent) === "number" ? String(own ?? parent) : "")
  return (
    <Input id={id} aria-label={label} type="number" className={cn("h-8 w-40 text-xs", own === undefined && mutedCls, className)} min={schema.minimum} max={schema.maximum} disabled={disabled}
      value={t.text} onFocus={t.onFocus} onBlur={t.onBlur} data-default={own === undefined || undefined}
      onChange={(e) => {
        t.set(e.target.value)
        const n = Number(e.target.value)
        onChange(e.target.value === "" || Number.isNaN(n) || same(n, parent) ? undefined : n)
      }} />
  )
}

const units = [{ value: "1", label: "秒" }, { value: "60", label: "分钟" }, { value: "3600", label: "小时" }]
const unitOf = (sec: unknown) => (typeof sec === "number" && sec > 0 ? (sec % 3600 === 0 ? 3600 : sec % 60 === 0 ? 60 : 1) : 60)

/** 时长（存的是秒）：数加单位（秒、分钟、小时）。框里是生效的时长；清空回到默认。 */
export function DurationInput({ own, parent, onChange, label, disabled, id, compact, muted }: ControlProps & { compact?: boolean; muted?: boolean }) {
  const eff = own ?? parent
  const [unit, setUnit] = React.useState(() => unitOf(eff))
  const t = useTyping(typeof eff === "number" && eff > 0 ? String(Math.round((eff / unit) * 1000) / 1000) : "")
  const gray = muted ?? own === undefined
  return (
    <div className="flex items-center gap-1">
      <Input id={id} aria-label={label} type="number" min={0} className={cn("h-8 text-xs", compact ? "w-20" : "w-28", gray && mutedCls)} disabled={disabled}
        value={t.text} onFocus={t.onFocus} onBlur={t.onBlur} title={typeof eff === "number" && eff > 0 ? durationText(eff) : undefined}
        onChange={(e) => {
          t.set(e.target.value)
          const n = Number(e.target.value)
          const sec = e.target.value === "" || Number.isNaN(n) ? undefined : Math.round(n * unit)
          onChange(sec === undefined || same(sec, parent) ? undefined : sec)
        }} />
      <Select value={String(unit)} items={units} disabled={disabled} onValueChange={(v) => setUnit(Number(v))}>
        <SelectTrigger size="sm" aria-label={`${label} 单位`} className={cn("w-20", gray && mutedCls)}><SelectValue /></SelectTrigger>
        <SelectContent>{units.map((u) => <SelectItem key={u.value} value={u.value}>{u.label}</SelectItem>)}</SelectContent>
      </Select>
    </div>
  )
}

/** 开关：显示生效的值；和默认一样就是没写。 */
export function BoolInput({ own, parent, onChange, label, disabled, id }: ControlProps) {
  const p = parent === true
  return <Switch id={id} aria-label={label} checked={own === undefined ? p : own === true} disabled={disabled} onCheckedChange={(v) => onChange(v === p ? undefined : v)} />
}

/** 下拉：显示生效的值（和默认一样时灰色），默认那一项后面标“默认”；选它就是没写。 */
export function EnumInput({ schema, own, parent, onChange, label, disabled, id, className }: ControlProps & { className?: string }) {
  const items = enumItems(schema, parent)
  const cur = own ?? parent
  return (
    <Select value={cur === undefined ? "" : String(cur)} items={items} disabled={disabled}
      onValueChange={(v) => {
        const x = schema.type === "integer" ? Number(v) : String(v ?? "")
        onChange(same(x, parent) ? undefined : x)
      }}>
      <SelectTrigger id={id} aria-label={label} size="sm" className={cn("w-56", own === undefined && mutedCls, className)}><SelectValue placeholder="请选择" /></SelectTrigger>
      <SelectContent>
        {items.map((o) => (
          <SelectItem key={o.value} value={o.value}>{o.label}{o.isDefault ? <span className="text-muted-foreground"> · 默认</span> : null}</SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

/** 列表框（不分先后的列表，例：模型白名单、透传请求头）：一行一项，框里是生效的列表（和默认一样时灰色）；清空回到默认。 */
export function LinesInput({ schema, own, parent, onChange, label, disabled, id }: ControlProps) {
  const numeric = schema.items?.type === "integer"
  const hex = numeric && schema.items?.maximum === 65535 // TLS 的编号按十六进制看
  const show = (x: unknown) => (hex && typeof x === "number" ? `0x${x.toString(16).padStart(4, "0")}` : String(x))
  const eff = own ?? parent
  const t = useTyping(Array.isArray(eff) ? eff.map(show).join("\n") : "")
  return (
    <Textarea id={id} aria-label={label} spellCheck={false} disabled={disabled} value={t.text} onFocus={t.onFocus} onBlur={t.onBlur}
      rows={Math.min(8, Math.max(2, t.text.split("\n").length))} data-default={own === undefined || undefined}
      placeholder="一行一个" className={cn("min-h-0 font-mono text-xs", own === undefined && mutedCls)}
      onChange={(e) => {
        t.set(e.target.value)
        const lines = e.target.value.split("\n").map((x) => x.trim()).filter(Boolean)
        const list = numeric ? lines.map((x) => Number(x)).filter((n) => !Number.isNaN(n)) : lines
        onChange(e.target.value.trim() === "" || same(list, parent ?? []) ? undefined : list)
      }} />
  )
}

/** 多段文字（例：系统提示的“前置内容”）：一段一个多行框，显示生效的几段（和默认一样时灰色）。 */
export function ParagraphsInput({ own, parent, onChange, label, disabled }: ControlProps) {
  const written = Array.isArray(own)
  const list = (written ? own : Array.isArray(parent) ? parent : []) as string[]
  const commit = (next: string[]) => onChange(same(next, parent ?? []) ? undefined : next)
  return (
    <div className="grid gap-1.5" role="group" aria-label={label}>
      {list.map((p, i) => (
        <div key={i} className="flex items-start gap-1">
          <Textarea aria-label={`${label} 第 ${i + 1} 段`} spellCheck={false} className={cn("min-h-16 text-xs", !written && mutedCls)} disabled={disabled} value={p}
            onChange={(e) => commit(list.map((x, j) => (j === i ? e.target.value : x)))} />
          <Button type="button" variant="ghost" size="icon-sm" aria-label={`删除第 ${i + 1} 段`} disabled={disabled} onClick={() => commit(list.filter((_, j) => j !== i))}><XIcon /></Button>
        </div>
      ))}
      <Button type="button" variant="outline" size="xs" className="justify-self-start" disabled={disabled} onClick={() => onChange([...list, ""])}>
        <PlusIcon data-icon="inline-start" />添加
      </Button>
    </div>
  )
}

const json = (v: unknown) => (v === undefined ? "" : JSON.stringify(v, null, 2))

/** 结构复杂的子项按 JSON 改：框里是生效的值（和默认一样时灰色）；写对了才交出去，写错时提示；清空回到默认。 */
export function JsonInput({ own, parent, onChange, label, disabled, id }: ControlProps) {
  const t = useTyping(json(own ?? parent))
  const [bad, setBad] = React.useState(false)
  return (
    <>
      <Textarea id={id} aria-label={label} spellCheck={false} className={cn("max-h-60 min-h-16 font-mono text-xs", own === undefined && mutedCls)} disabled={disabled}
        value={t.text} onFocus={t.onFocus} onBlur={() => { t.onBlur(); setBad(false) }}
        onChange={(e) => {
          t.set(e.target.value)
          try {
            const v = e.target.value.trim() ? JSON.parse(e.target.value) : undefined
            onChange(v === undefined || same(v, parent) ? undefined : v)
            setBad(false)
          } catch {
            setBad(true)
          }
        }} />
      {bad ? <p className="text-xs text-destructive">请输入有效 JSON</p> : null}
    </>
  )
}

// ───────────── 行的样子、行尾按钮 ─────────────

/** 一行的颜色：灰色是没动的默认行；删除线是删掉的默认行。 */
const stateCls: Record<SlotState, string> = {
  default: "text-muted-foreground [&_input]:text-muted-foreground [&_[data-slot=select-trigger]]:text-muted-foreground",
  changed: "",
  added: "",
  deleted: "bg-muted/40 text-muted-foreground line-through [&_input]:text-muted-foreground [&_input]:line-through [&_[data-slot=select-trigger]]:line-through",
}

/** 行尾的按钮：上移、下移（有先后的才有）、删除；删掉的默认行只有“撤销”。 */
function RowButtons({ n, state, disabled, onUp, onDown, onRemove, onUndo }: {
  n: number
  state: SlotState
  disabled?: boolean
  onUp?: () => void
  onDown?: () => void
  onRemove: () => void
  onUndo: () => void
}) {
  if (state === "deleted") {
    return (
      <div className="flex justify-end">
        <Button type="button" variant="ghost" size="icon-sm" aria-label={`撤销删除第 ${n} 行`} title="撤销" disabled={disabled} onClick={onUndo}><Undo2Icon /></Button>
      </div>
    )
  }
  return (
    <div className="flex justify-end">
      {onUp ? <Button type="button" variant="ghost" size="icon-sm" aria-label={`上移第 ${n} 行`} disabled={disabled} onClick={onUp}><ArrowUpIcon /></Button> : null}
      {onDown ? <Button type="button" variant="ghost" size="icon-sm" aria-label={`下移第 ${n} 行`} disabled={disabled} onClick={onDown}><ArrowDownIcon /></Button> : null}
      <Button type="button" variant="ghost" size="icon-sm" aria-label={`删除第 ${n} 行`} disabled={disabled} onClick={onRemove}><XIcon /></Button>
    </div>
  )
}

/**
 * 行的编辑状态：行放在控件自己这里（删掉的默认行、还没填的空行都要留着画），每次改完交出 encode(行)。
 * 外面换了值（例：取消、保存后重新读）时按新的 own 重建；自己交出去的值不重建（会丢掉空行、删掉的行）。
 */
function useSlots<S>(own: unknown, parent: unknown, init: () => S[], encode: (s: S[]) => unknown, onChange: (v: unknown) => void) {
  const [slots, setSlots] = React.useState<S[]>(init)
  const key = JSON.stringify([own ?? null, parent ?? null])
  const [synced, setSynced] = React.useState(key)
  if (key !== synced) {
    setSynced(key)
    setSlots(init())
  }
  const commit = (next: S[]) => {
    setSlots(next)
    const v = encode(next)
    setSynced(JSON.stringify([v ?? null, parent ?? null]))
    onChange(v)
  }
  return [slots, commit] as const
}

/** 批量粘贴：一行一项，粘贴进来的整份换掉现在的列表。 */
function PasteDialog({ open, onOpenChange, text, onApply, label }: { open: boolean; onOpenChange: (o: boolean) => void; text: string; onApply: (t: string) => void; label: string }) {
  const [v, setV] = React.useState(text)
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader><DialogTitle>批量粘贴</DialogTitle></DialogHeader>
        <Textarea aria-label={`${label} 批量粘贴`} spellCheck={false} className="field-sizing-fixed min-h-64 font-mono text-xs" value={v} placeholder="一行一个" onChange={(e) => setV(e.target.value)} />
        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
          <Button type="button" onClick={() => { onApply(v); onOpenChange(false) }}>应用</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

// ───────────── 有先后的列表 ─────────────

/**
 * 有先后的列表（x-ordered，例：请求头顺序、beta 顺序）：编号行，一行一个框；上移、下移、删除，默认的项也一样能改、能挪、能删。
 * 灰色是没动的默认项（值和位置都没变）；删掉的默认项画删除线，能撤销。“批量粘贴”一次换掉整份。
 */
export function OrderedList({ own, parent, onChange, label, disabled }: ControlProps) {
  const base = (Array.isArray(parent) ? parent : []) as string[]
  const mine = Array.isArray(own) ? (own as string[]) : undefined
  const [slots, commit] = useSlots<Slot<string>>(own, parent, () => slotsOfList(base, mine), (s) => encodeList(base, s), onChange)
  const [paste, setPaste] = React.useState(false)
  let live = 0
  const set = (i: number, patch: Partial<Slot<string>>) => commit(slots.map((s, j) => (j === i ? { ...s, ...patch } : s)))
  return (
    <div className="grid gap-1.5" role="group" aria-label={label}>
      <ol className="overflow-hidden rounded-md border">
        {slots.length === 0 ? <li className="px-2 py-3 text-center text-xs text-muted-foreground">暂无</li> : null}
        {slots.map((s, i) => {
          const at = s.deleted ? -1 : live++
          const state = slotState(s, base, true, at)
          return (
            <li key={i} className={cn("grid grid-cols-[2rem_1fr_auto] items-center gap-1 border-t px-1 py-0.5 first:border-t-0", stateCls[state])} data-row={state}>
              <span className="text-right text-xs text-muted-foreground tabular-nums no-underline">{s.deleted ? "" : at + 1}</span>
              <Input aria-label={`${label} 第 ${i + 1} 行`} className={cn("h-7 border-transparent bg-transparent font-mono text-xs shadow-none", state !== "changed" && state !== "added" && mutedCls)} spellCheck={false}
                disabled={disabled || s.deleted} value={s.value} onChange={(e) => set(i, { value: e.target.value })} />
              <RowButtons n={i + 1} state={state} disabled={disabled}
                onUp={i > 0 ? () => commit(move(slots, i, -1)) : undefined} onDown={i < slots.length - 1 ? () => commit(move(slots, i, 1)) : undefined}
                onRemove={() => (s.origin === null ? commit(slots.filter((_, j) => j !== i)) : set(i, { deleted: true }))}
                onUndo={() => set(i, { deleted: false, value: base[s.origin!] })} />
            </li>
          )
        })}
      </ol>
      <div className="flex flex-wrap gap-1.5">
        <Button type="button" variant="outline" size="xs" disabled={disabled} onClick={() => commit([...slots, { origin: null, value: "", deleted: false }])}><PlusIcon data-icon="inline-start" />添加</Button>
        <Button type="button" variant="ghost" size="xs" disabled={disabled} onClick={() => setPaste(true)}><ClipboardPasteIcon data-icon="inline-start" />批量粘贴</Button>
      </div>
      {paste ? (
        <PasteDialog open={paste} onOpenChange={setPaste} label={label} text={slots.filter((s) => !s.deleted).map((s) => s.value).join("\n")}
          onApply={(t) => commit(slotsOfPaste(base, t))} />
      ) : null}
    </div>
  )
}

// ───────────── 表格 ─────────────

/** 表格里的一格：按这一列的类型画。 */
function Cell({ schema, value, onChange, label, disabled, muted }: {
  schema: JSONSchema
  value: unknown
  onChange: (v: unknown) => void
  label: string
  disabled?: boolean
  muted?: boolean
}) {
  if (schema.enum) {
    const items = enumItems(schema, undefined)
    return (
      <Select value={value === undefined ? "" : String(value)} items={items} disabled={disabled}
        onValueChange={(v) => onChange(schema.type === "integer" ? Number(v) : String(v ?? ""))}>
        <SelectTrigger aria-label={label} size="sm" className={cn("w-full min-w-28", muted && mutedCls)}><SelectValue placeholder="请选择" /></SelectTrigger>
        <SelectContent>{items.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectContent>
      </Select>
    )
  }
  switch (schema.type) {
    case "boolean":
      return <Checkbox aria-label={label} checked={value === true} disabled={disabled} onCheckedChange={(v) => onChange(v === true)} />
    case "integer":
    case "number":
      if (schema["x-unit"] === "秒") return <DurationInput compact schema={schema} own={value === 0 ? undefined : value} parent={undefined} onChange={onChange} label={label} disabled={disabled} muted={muted} />
      return <Input aria-label={label} type="number" className={cn("h-8 w-24 text-xs", muted && mutedCls)} disabled={disabled} min={schema.minimum} value={typeof value === "number" && value !== 0 ? String(value) : ""}
        onChange={(e) => onChange(e.target.value === "" ? undefined : Number(e.target.value))} />
    default:
      return <Input aria-label={label} className={cn("h-8 font-mono text-xs", muted && mutedCls)} disabled={disabled} spellCheck={false} value={typeof value === "string" ? value : ""}
        onChange={(e) => onChange(e.target.value)} />
  }
}

type Row = Record<string, unknown>

const colWidth = (c: JSONSchema) => (c.type === "boolean" ? "3.5rem" : c.enum ? "minmax(7rem,1.3fr)" : c["x-unit"] ? "auto" : "minmax(6rem,1fr)")

/**
 * 表格：数组的每一项是一行（项是只有简单字段的对象），列按字段的中文名。默认的行和别的行一样能改每一格、能删（v5-detail）。
 *   - 按行合并的表（schema 有 x-row-keys，例：错误处理）：只写改了、加了的行，删掉的默认行写删除标记（x-row-delete）。
 *     这种表不按先后查，没有上移下移。
 *   - 别的表（例：请求头、请求头顺序）：整个换；有上移下移。和默认一样时不写。
 * presets 是一键加的行（schema 的 x-presets）。删除标记那一列（x-row-delete）不画：删就是行尾的删除按钮。
 */
export function RowsTable({ schema, own, parent, onChange, label, disabled }: ControlProps) {
  const keys = schema["x-row-keys"]
  const del = schema["x-row-delete"]
  const cols = ordered(schema.items ?? {}).filter(([k]) => !(keys && k === del))
  const base = (Array.isArray(parent) ? parent : []) as Row[]
  const mine = Array.isArray(own) ? (own as Row[]) : undefined
  const [slots, commit] = useSlots<Slot<Row>>(own, parent,
    () => (keys ? slotsOfRows(keys, del, base, mine) : slotsOfList(base, mine)),
    (s) => (keys ? encodeRows(keys, del, base, s) : encodeList(base, s)), onChange)
  const set = (i: number, patch: Partial<Slot<Row>>) => commit(slots.map((s, j) => (j === i ? { ...s, ...patch } : s)))
  const edit = (i: number, col: string, v: unknown) => {
    const row = { ...slots[i].value, [col]: v }
    if (v === undefined || v === "") delete row[col]
    set(i, { value: row })
  }
  const presets = schema["x-presets"] ?? []
  const grid = { gridTemplateColumns: `${cols.map(([, c]) => colWidth(c)).join(" ")} ${keys ? "2.25rem" : "6.5rem"}` }
  // 按行合并的表：同一组键写了两行时提示（后端拒绝）。
  const seen = new Map<string, number>()
  const dup = slots.map((s) => {
    if (!keys || s.deleted) return false
    const k = JSON.stringify(keys.map((c) => s.value[c] || null))
    seen.set(k, (seen.get(k) ?? 0) + 1)
    return seen.get(k)! > 1
  })
  return (
    <div className="grid gap-1.5" role="group" aria-label={label}>
      <div className="overflow-x-auto rounded-md border">
        <div className="min-w-[36rem]">
          <div className="grid items-center gap-2 bg-muted/50 px-2 py-1.5 text-xs text-muted-foreground" style={grid}>
            {cols.map(([k, c]) => <span key={k}>{c.title ?? k}</span>)}<span />
          </div>
          {slots.length === 0 ? <p className="border-t px-2 py-3 text-center text-xs text-muted-foreground">暂无</p> : null}
          {slots.map((s, i) => {
            const state = keys ? rowState(s, base) : slotState(s, base)
            return (
              <div key={i} className={cn("grid items-center gap-2 border-t px-2 py-1", stateCls[state], dup[i] && "bg-destructive/10")} style={grid} data-row={state}
                title={dup[i] ? "重复" : undefined}>
                {cols.map(([k, c]) => (
                  <Cell key={k} schema={c} value={s.value[k]} label={`${label} 第 ${i + 1} 行 ${c.title ?? k}`} disabled={disabled || s.deleted}
                    muted={state === "default" || state === "deleted"} onChange={(v) => edit(i, k, v)} />
                ))}
                <RowButtons n={i + 1} state={state} disabled={disabled}
                  onUp={!keys && i > 0 ? () => commit(move(slots, i, -1)) : undefined}
                  onDown={!keys && i < slots.length - 1 ? () => commit(move(slots, i, 1)) : undefined}
                  onRemove={() => (s.origin === null ? commit(slots.filter((_, j) => j !== i)) : set(i, { deleted: true }))}
                  onUndo={() => set(i, { deleted: false, value: base[s.origin!] })} />
              </div>
            )
          })}
        </div>
      </div>
      {dup.some(Boolean) ? <p className="text-xs text-destructive">状态码和错误码重复</p> : null}
      <div className="flex flex-wrap gap-1.5">
        <Button type="button" variant="outline" size="xs" disabled={disabled} onClick={() => commit([...slots, { origin: null, value: {}, deleted: false }])}><PlusIcon data-icon="inline-start" />添加</Button>
        {presets.map((p) => (
          <Button key={p.title} type="button" variant="ghost" size="xs" disabled={disabled} onClick={() => commit([...slots, { origin: null, value: { ...p.row }, deleted: false }])}>
            <PlusIcon data-icon="inline-start" />{p.title}
          </Button>
        ))}
      </div>
    </div>
  )
}

// ───────────── 映射 ─────────────

/**
 * 映射（例：模型映射、模型目录、套餐名称）：一行一个键。默认的键也能改名、改值、删（v5-detail）：
 * 只写改了、加了的键，删掉的默认键写 null（后端 opt.Load：映射里写 null 是删掉上一层的这个键）。
 * 值是简单值的画一列（例：请求模型 → 实际模型）；值是对象的（模型目录）按字段画几列。check 查键的写法（例：映射的 * 只能写在最后）。
 */
export function MapRows({ schema, own, parent, onChange, label, disabled, check }: ControlProps & { check?: (k: string) => string }) {
  const v = isMap(schema.additionalProperties) ? schema.additionalProperties : {}
  const objCols = v.properties ? ordered(v) : null
  const numeric = !objCols && v.type !== "string"
  const base = (isMap(parent) ? parent : {}) as Record<string, unknown>
  const mine = isMap(own) ? own : undefined
  const [slots, commit] = useSlots<MapSlot>(own, parent, () => slotsOfMap(base, mine), (s) => encodeMap(base, s), onChange)
  const set = (i: number, patch: Partial<MapSlot>) => commit(slots.map((s, j) => (j === i ? { ...s, ...patch } : s)))
  const from = schema["x-key-title"] ?? (schema["x-catalog"] ? "模型" : "键")
  const to = schema["x-value-title"] ?? "值"
  const cols = objCols ?? [["", { ...v, title: to }] as [string, JSONSchema]]
  const grid = { gridTemplateColumns: `minmax(8rem,1.2fr) ${objCols ? "" : "1rem "}${cols.map(([, c]) => colWidth(c)).join(" ")} 2.25rem` }
  const live = slots.filter((s) => !s.deleted).map((s) => s.key.trim())
  return (
    <div className="grid gap-1.5" role="group" aria-label={label}>
      <div className="overflow-x-auto rounded-md border">
        <div className="min-w-[36rem]">
          <div className="grid items-center gap-2 bg-muted/50 px-2 py-1.5 text-xs text-muted-foreground" style={grid}>
            <span>{from}</span>{objCols ? null : <span />}{cols.map(([k, c]) => <span key={k}>{c.title ?? k}</span>)}<span />
          </div>
          {slots.length === 0 ? <p className="border-t px-2 py-3 text-center text-xs text-muted-foreground">暂无</p> : null}
          {slots.map((s, i) => {
            const state = mapState(s, base)
            const k = s.key.trim()
            const problem = s.deleted || !k ? "" : (check?.(k) || (live.indexOf(k) !== live.lastIndexOf(k) ? "重复，以最后一行为准" : ""))
            const obj = (isMap(s.value) ? s.value : {}) as Row
            return (
              <div key={i} className={cn("border-t", stateCls[state])} data-row={state}>
                <div className="grid items-center gap-2 px-2 py-1" style={grid}>
                  <Input aria-label={`${label} 第 ${i + 1} 行 ${from}`} className={cn("h-8 font-mono text-xs", state !== "changed" && state !== "added" && mutedCls)} spellCheck={false} disabled={disabled || s.deleted}
                    value={s.key} onChange={(e) => set(i, { key: e.target.value })} />
                  {objCols ? null : <ArrowRightIcon className="size-3.5 text-muted-foreground" />}
                  {objCols
                    ? objCols.map(([c, cs]) => (
                      <Cell key={c} schema={cs} value={obj[c]} label={`${label} 第 ${i + 1} 行 ${cs.title ?? c}`} disabled={disabled || s.deleted}
                        muted={state === "default" || state === "deleted"}
                        onChange={(x) => {
                          const row = { ...obj, [c]: x }
                          if (x === undefined || x === "") delete row[c]
                          set(i, { value: row })
                        }} />
                    ))
                    : (
                      <Input aria-label={`${label} 第 ${i + 1} 行 ${to}`} className={cn("h-8 font-mono text-xs", state !== "changed" && state !== "added" && mutedCls)} spellCheck={false} disabled={disabled || s.deleted}
                        type={numeric ? "number" : undefined} value={str(s.value)}
                        onChange={(e) => set(i, { value: numeric ? (e.target.value === "" ? "" : Number(e.target.value)) : e.target.value })} />
                    )}
                  <RowButtons n={i + 1} state={state} disabled={disabled}
                    onRemove={() => (s.origin === null ? commit(slots.filter((_, j) => j !== i)) : set(i, { deleted: true }))}
                    onUndo={() => set(i, { deleted: false, key: s.origin!, value: base[s.origin!] })} />
                </div>
                {problem ? <p className="px-2 pb-1 text-xs text-destructive no-underline">{problem}</p> : null}
              </div>
            )
          })}
        </div>
      </div>
      <Button type="button" variant="outline" size="xs" className="justify-self-start" disabled={disabled}
        onClick={() => commit([...slots, { origin: null, key: "", value: objCols ? {} : "", deleted: false }])}>
        <PlusIcon data-icon="inline-start" />添加
      </Button>
    </div>
  )
}
