import * as React from "react"
import { ChevronDownIcon, SearchIcon, Undo2Icon } from "lucide-react"

import {
  BoolInput, DurationInput, EnumInput, JsonInput, LinesInput, LongText, MapRows, NumberInput, OrderedList, ParagraphsInput, RowsTable, SecretInput, TextInput,
  type ControlProps,
} from "@/components/options-form/controls"
import {
  checkModelKey, defaultSections, flatten, getAt, isMap, kindOf, matches, ordered, prune, pruneLayer, setAt, type Item, type JSONSchema, type Layer,
} from "@/components/options-form/schema"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Field as ShadField, FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { cn } from "@/lib/utils"

export type OptionsFormProps = {
  /** 选项的 JSON Schema：接入详情里这个平台/客户端/号用的转换器的 schema（多个转换器合在一起）。 */
  schema: JSONSchema
  /** 上一层默认值（平台设置页：内置默认值；号的设置：默认值叠上平台设置），官方原文已填进空着的长文字（fillOriginals）。 */
  inherited: Layer
  /** 这一层写了的项（只含写了的键）。例：{model_map: {"claude-opus-*": "gemini-4-neon-high"}}。 */
  value: Layer
  onChange: (v: Layer) => void
  /** 换掉某一项的控件（键是配置键，例：号的设置把“请求头”画成号自己的请求头表）。名字、说明照 schema。 */
  slots?: Record<string, React.ReactNode | { control: React.ReactNode; own?: unknown; reset?: () => void }>
  /** 放在某一组最前面的东西（键是组，例：号的并发数放在“连接”）。 */
  extra?: Record<string, React.ReactNode>
  /** page：顶上一排吸顶目录、下面设置（接入设置页）；dialog：顶上一排分组按钮（账号设置对话框）。 */
  layout?: "page" | "dialog"
  disabled?: boolean
}

/** 一组：键、中文名、这一组的项。 */
type Group = { key: string; title: string; items: Item[] }

/**
 * 设置表单（接入设置页、账号设置对话框共用）：按选项的 JSON Schema 自动生成，
 * 按用途分组（schema 的 x-section，组的先后照根上的 x-sections），所有组顺着往下排；目录点了跳到那一组。
 * 搜索按中文名或配置键找，只留匹配的项。每项显示中文名和一句说明，不显示英文键名。
 * 控件怎么表示默认值见 controls.tsx：框里直接放生效的值，灰色是和默认一样；只把改了的写进这一层。
 */
export function OptionsForm({ schema, inherited, value, onChange, slots = {}, extra = {}, layout = "page", disabled }: OptionsFormProps) {
  const [q, setQ] = React.useState("")
  const items = React.useMemo(() => flatten(schema), [schema])
  const overrides = React.useMemo(() => pruneLayer(schema, value, inherited), [schema, value, inherited])
  const sections = schema["x-sections"] ?? defaultSections
  const groups: Group[] = sections
    .map((s) => ({ ...s, items: items.filter((it) => it.section === s.key && matches(it, q)) }))
    .filter((g) => g.items.length > 0 || (!q && extra[g.key]))
  const [active, setActive] = React.useState("")
  const box = React.useRef<HTMLDivElement>(null)
  const jump = (key: string) => {
    setActive(key)
    box.current?.querySelector(`[data-section="${key}"]`)?.scrollIntoView({ behavior: "smooth", block: "start" })
  }
  // 目录跟着滚动标出当前的组（只在整页布局）。
  const keys = groups.map((g) => g.key).join(",")
  React.useEffect(() => {
    if (layout !== "page" || !box.current) return
    const els = [...box.current.querySelectorAll<HTMLElement>("[data-section]")]
    const seen = new Map<string, boolean>()
    const obs = new IntersectionObserver((es) => {
      for (const e of es) seen.set((e.target as HTMLElement).dataset.section!, e.isIntersecting)
      const first = els.find((el) => seen.get(el.dataset.section!))
      if (first) setActive(first.dataset.section!)
    }, { rootMargin: "-104px 0px -55% 0px" })
    els.forEach((el) => obs.observe(el))
    return () => obs.disconnect()
  }, [layout, keys])

  // 搜索词变了：设置区的顶上露出来（结果从第一组开始看）。
  React.useEffect(() => {
    const top = box.current?.getBoundingClientRect().top
    if (q && top !== undefined && top < 0) box.current?.scrollIntoView({ block: "start" })
  }, [q])
  const set = (it: Item, v: unknown) => onChange(setAt(value, it.path, v))
  const row = (it: Item) => {
    const parent = getAt(inherited, it.path)
    const own = getAt(value, it.path)
    const slot = slots[it.key]
    const custom = slot && typeof slot === "object" && "control" in slot ? slot : null
    const changed = getAt(overrides, it.path) !== undefined || (custom?.own !== undefined)
    const reset = () => custom?.reset ? custom.reset() : onChange(setAt(value, it.path, undefined))
    return (
      <Field key={it.key} name={it.key} schema={it.schema} htmlFor={`opt-${it.key}`}
        action={changed && !disabled ? <ResetButton label={it.title} onClick={reset} /> : null}>
        {custom ? custom.control : (slot as React.ReactNode) ?? <Control id={`opt-${it.key}`} schema={it.schema} own={own} parent={parent} label={it.title} onChange={(v) => set(it, v)} disabled={disabled}
          check={it.path[it.path.length - 1] === "model_map" ? checkModelKey : undefined} />}
      </Field>
    )
  }
  const search = (
    <InputGroup className="h-8">
      <InputGroupAddon><SearchIcon /></InputGroupAddon>
      <InputGroupInput aria-label="搜索设置" placeholder="搜索设置" value={q} onChange={(e) => setQ(e.target.value)} />
    </InputGroup>
  )
  const body = (
    <div className="flex min-w-0 flex-col gap-4">
      {groups.length === 0 ? <p className="py-8 text-center text-sm text-muted-foreground">{q ? "没有匹配的设置" : "暂无配置项"}</p> : null}
      {groups.map((g) => (
        <Card key={g.key} size="sm" data-section={g.key} className="scroll-mt-32 pt-0">
          <CardHeader className="border-b bg-muted/20 py-3"><CardTitle>{g.title}</CardTitle></CardHeader>
          <CardContent className="grid gap-5">
            {q ? null : extra[g.key]}
            {g.items.map(row)}
          </CardContent>
        </Card>
      ))}
    </div>
  )
  if (layout === "dialog") {
    return (
      <div ref={box} className="flex flex-col gap-3">
        <div className="sticky -top-4 z-10 -mx-4 flex flex-col gap-2 border-b bg-popover px-4 py-2">
          {search}
          <nav aria-label="目录" className="flex flex-wrap gap-1">
            {groups.map((g) => (
              <Button key={g.key} type="button" variant={active === g.key ? "secondary" : "ghost"} size="xs" onClick={() => jump(g.key)}>{g.title}</Button>
            ))}
          </nav>
        </div>
        {body}
      </div>
    )
  }
  return (
    <div ref={box} className="flex min-w-0 flex-col gap-4">
      <div className="sticky top-12 z-10 -mx-1 flex flex-wrap items-center gap-2 bg-background/90 px-1 py-2 backdrop-blur">
        <div className="w-full sm:w-52">{search}</div>
        <nav aria-label="目录" className="flex flex-wrap gap-1">
          {groups.map((g) => (
            <Button key={g.key} type="button" variant={active === g.key ? "secondary" : "ghost"} size="xs"
              aria-current={active === g.key ? "true" : undefined} onClick={() => jump(g.key)}>{g.title}</Button>
          ))}
        </nav>
      </div>
      {body}
    </div>
  )
}

/** 本层改过才有：清掉这一层的值，回到继承的上一层。 */
function ResetButton({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <Button type="button" variant="ghost" size="xs" className="text-muted-foreground" aria-label={`${label} 重置`} data-reset={label} onClick={onClick}>
      <Undo2Icon data-icon="inline-start" />重置
    </Button>
  )
}

/** 一项：中文名、一句说明、右上角的“重置”（本层改过才有）、控件。 */
export function Field({ name, schema, children, htmlFor, action, onReset }: { name: string; schema: JSONSchema; children: React.ReactNode; htmlFor?: string; action?: React.ReactNode; onReset?: () => void }) {
  if (onReset) action = <ResetButton label={schema.title ?? name} onClick={onReset} />
  if (kindOf(schema) === "bool") {
    // 开关照 shadcn 的横排写法：中文名和说明在左，开关在右，开关不拉宽；重置放在开关旁边。
    return (
      <ShadField orientation="horizontal" className="justify-between gap-4" data-option={name}>
        <FieldContent className="gap-0.5">
          <FieldLabel htmlFor={htmlFor ?? `opt-${name}`}>{schema.title ?? name}</FieldLabel>
          {schema.description ? <FieldDescription className="text-xs">{schema.description}</FieldDescription> : null}
        </FieldContent>
        <div className="flex shrink-0 items-center gap-1.5">{action}{children}</div>
      </ShadField>
    )
  }
  return (
    <ShadField className="gap-1.5" data-option={name}>
      <div className="flex items-center gap-2">
        <FieldLabel htmlFor={htmlFor ?? `opt-${name}`}>{schema.title ?? name}</FieldLabel>
        {action ? <span className="ml-auto">{action}</span> : null}
      </div>
      {schema.description ? <FieldDescription className="text-xs">{schema.description}</FieldDescription> : null}
      {children}
    </ShadField>
  )
}

/** 按这一项的类型选控件。 */
export function Control(p: ControlProps & { check?: (k: string) => string }) {
  switch (kindOf(p.schema)) {
    case "bool": return <BoolInput {...p} />
    case "enum": return <EnumInput {...p} />
    case "string": return <TextInput {...p} />
    case "secret": return <SecretInput {...p} />
    case "original":
    case "text": return <LongText {...p} />
    case "number": return <NumberInput {...p} />
    case "duration": return <DurationInput {...p} />
    case "ordered": return <OrderedList {...p} />
    case "list":
    case "numbers": return <LinesInput {...p} />
    case "paragraphs": return <ParagraphsInput {...p} />
    case "rows":
    case "table": return <RowsTable {...p} />
    case "map":
    case "objmap": return <MapRows {...p} />
    case "object": return <ObjectFields {...p} />
    default: return <JsonInput {...p} />
  }
}

/** 结构（例：TLS 档案）：里层再画一张小表单，默认收起。里层每项同样只写改了的。 */
function ObjectFields({ schema, own, parent, onChange, label, disabled }: ControlProps) {
  const [open, setOpen] = React.useState(false)
  const mine = isMap(own) ? own : {}
  const theirs = isMap(parent) ? parent : {}
  const set = (k: string, v: unknown) => {
    const next = { ...mine }
    if (v === undefined) delete next[k]
    else next[k] = v
    onChange(Object.keys(next).length ? next : undefined)
  }
  return (
    <div className="rounded-md border">
      <Button type="button" variant="ghost" size="sm" className="w-full justify-start rounded-none text-muted-foreground" aria-expanded={open} aria-label={`展开${label}`} onClick={() => setOpen(!open)}>
        <ChevronDownIcon data-icon="inline-start" className={cn("transition-transform", !open && "-rotate-90")} />
        {ordered(schema).length} 项
      </Button>
      {open ? (
        <div className="grid gap-4 border-t px-3 py-3">
          {ordered(schema).map(([k, s]) => (
            <Field key={k} name={k} schema={s} htmlFor={`opt-${label}-${k}`}
              action={!disabled && prune(s, mine[k], theirs[k]) !== undefined ? <ResetButton label={`${label} ${s.title ?? k}`} onClick={() => set(k, undefined)} /> : null}>
              <Control id={`opt-${label}-${k}`} schema={s} own={mine[k]} parent={theirs[k]} label={`${label} ${s.title ?? k}`} onChange={(v) => set(k, v)} disabled={disabled} />
            </Field>
          ))}
        </div>
      ) : null}
    </div>
  )
}
