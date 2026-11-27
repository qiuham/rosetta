import * as React from "react"
import { ArrowRightIcon, PlusIcon, XIcon } from "lucide-react"

import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"

type Value = string | number

/**
 * 一张能随时加、删、改的两列表（键 → 值）：模型映射（请求模型 → 实际模型）、默认参数（参数 → 值）都用它。
 * 编辑时按行存（键可以暂时重复、为空），每次改完把非空的行交给 onChange。键重复时后一行盖前一行，并在行下提示。
 * check 查一行的键写法（例：映射的 * 只能写在最后）；返回说给人听的问题，没问题返回空串。
 * inherited 是上一层的行：灰色显示，键只读；改它的值就成了这一层的行（正常颜色）。这一层写了同一个键就盖掉它。
 */
export function MapTable<V extends Value = string>({ value, onChange, from, to, fromPlaceholder, toPlaceholder, check, inherited, disabled, label, emptyValue, numeric }: {
  value: Record<string, V>
  onChange: (v: Record<string, V>) => void
  from: string
  to: string
  fromPlaceholder?: string
  toPlaceholder?: string
  check?: (key: string) => string
  inherited?: Record<string, Value>
  disabled?: boolean
  /** 给读屏和端到端脚本用的名字，例“模型映射”。 */
  label: string
  /** 值能不能留空。默认不能：值空的行不算。 */
  emptyValue?: boolean
  /** 值是数（例：默认参数）。 */
  numeric?: boolean
}) {
  const [rows, setRows] = React.useState<Array<[string, string]>>(() => Object.entries(value).map(([k, v]) => [k, String(v)]))
  // 外面整个换了值（例：恢复、套用推荐）时跟着换；自己编辑引起的变化不重设（会丢掉空行）。
  const last = React.useRef(JSON.stringify(value))
  React.useEffect(() => {
    const s = JSON.stringify(value)
    if (s !== last.current) {
      last.current = s
      setRows(Object.entries(value).map(([k, v]) => [k, String(v)]))
    }
  }, [value])
  const commit = (next: Array<[string, string]>) => {
    setRows(next)
    const out: Record<string, V> = {}
    for (const [k, v] of next) {
      if (!k.trim() || (!emptyValue && !v.trim())) continue
      out[k.trim()] = (numeric ? Number(v) : v.trim()) as V
    }
    last.current = JSON.stringify(out)
    onChange(out)
  }
  // 改了灰色行的值：它挪到这一层的行里，光标跟过去
  const box = React.useRef<HTMLDivElement>(null)
  const focus = React.useRef<number | null>(null)
  React.useEffect(() => {
    if (focus.current === null) return
    const el = box.current?.querySelector<HTMLInputElement>(`[data-own="${focus.current}"]`)
    focus.current = null
    if (el) {
      el.focus()
      if (el.type !== "number") el.setSelectionRange(el.value.length, el.value.length)
    }
  })
  const keys = rows.map(([k]) => k.trim())
  const shadowed = Object.entries(inherited ?? {}).filter(([k]) => !keys.includes(k))
  const cols = "grid grid-cols-[1fr_auto_1fr_2rem] items-center gap-2"
  return (
    <div ref={box} className="grid gap-1.5" role="group" aria-label={label}>
      {rows.length + shadowed.length > 0 ? (
        <div className={`${cols} text-xs text-muted-foreground`}>
          <span>{from}</span><span /><span>{to}</span><span />
        </div>
      ) : null}
      {shadowed.map(([k, v]) => (
        <div key={`i-${k}`} className={cols} data-row="default">
          <span className="truncate px-3 font-mono text-xs text-muted-foreground">{k}</span>
          <ArrowRightIcon className="size-3.5 text-muted-foreground" />
          <Input aria-label={`${label} ${k} ${to}`} className="h-8 font-mono text-xs text-muted-foreground" value={String(v)} disabled={disabled}
            type={numeric ? "number" : undefined}
            onChange={(e) => { focus.current = rows.length; commit([...rows, [k, e.target.value]]) }} />
          <span />
        </div>
      ))}
      {rows.map(([k, v], i) => {
        const problem = (check && k.trim() ? check(k.trim()) : "") || (k.trim() && keys.indexOf(k.trim()) !== i ? "重复，以此行为准" : "")
        return (
          <div key={i} className="grid gap-1" data-row="own">
            <div className={cols}>
              <Input aria-label={`${label} 第 ${i + 1} 行 ${from}`} className="h-8 font-mono text-xs" value={k} placeholder={fromPlaceholder} disabled={disabled}
                onChange={(e) => commit(rows.map((r, j) => (j === i ? [e.target.value, r[1]] : r)))} />
              <ArrowRightIcon className="size-3.5 text-muted-foreground" />
              <Input aria-label={`${label} 第 ${i + 1} 行 ${to}`} data-own={i} className="h-8 font-mono text-xs" value={v} placeholder={toPlaceholder} disabled={disabled}
                type={numeric ? "number" : undefined}
                onChange={(e) => commit(rows.map((r, j) => (j === i ? [r[0], e.target.value] : r)))} />
              <Button type="button" variant="ghost" size="icon-sm" aria-label={`删除第 ${i + 1} 行`} disabled={disabled}
                onClick={() => commit(rows.filter((_, j) => j !== i))}><XIcon /></Button>
            </div>
            {problem ? <p className="text-xs text-destructive">{problem}</p> : null}
          </div>
        )
      })}
      <Button type="button" variant="outline" size="xs" className="justify-self-start" disabled={disabled} onClick={() => setRows([...rows, ["", ""]])}>
        <PlusIcon data-icon="inline-start" />添加
      </Button>
    </div>
  )
}
