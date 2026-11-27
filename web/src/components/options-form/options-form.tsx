import * as React from "react"
import { ChevronDownIcon, SearchIcon } from "lucide-react"

import {
  BoolInput, DurationInput, EnumInput, JsonInput, LinesInput, LongText, MapRows, NumberInput, OrderedList, ParagraphsInput, RowsTable, SecretInput, TextInput,
  type ControlProps,
} from "@/components/options-form/controls"
import { CompareButton } from "@/components/options-form/diff-view"
import {
  checkModelKey, defaultSections, diffShape, flatten, getAt, isMap, kindOf, matches, mergeValue, ordered, setAt, type Item, type JSONSchema, type Layer,
} from "@/components/options-form/schema"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card"
import { Field as ShadField, FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { cn } from "@/lib/utils"

export type OptionsFormProps = {
  /** 选项的 JSON Schema：GET /converters 里这个号（或插件）用的转换器的 schema（插件页把宿主的键和几个转换器的合在一起）。 */
  schema: JSONSchema
  /** 默认值（插件设置页：第 1 层默认值；号的设置：默认值叠上插件设置），官方原文已填进空着的长文字（fillOriginals）。 */
  inherited: Layer
  /** “对比官方”比的值：第 1 层默认值（填了官方原文）。不给时用 inherited。 */
  official?: Layer
  /** 这一层写了的项（只含写了的键）。例：{model_map: {"claude-opus-*": "gemini-4-neon-high"}}。 */
  value: Layer
  onChange: (v: Layer) => void
  /** 换掉某一项的控件（键是配置键，例：号的设置把“请求头”画成号自己的请求头表）。名字、说明照 schema。 */
  slots?: Record<string, React.ReactNode>
  /** 放在某一组最前面的东西（键是组，例：号的并发数放在“连接”）。 */
  extra?: Record<string, React.ReactNode>
  /** page：左边目录、右边设置（插件详情页）；dialog：顶上一排分组按钮（账号设置对话框）。 */
  layout?: "page" | "dialog"
  disabled?: boolean
}

/** 一组：键、中文名、这一组的项。 */
type Group = { key: string; title: string; items: Item[] }

/**
 * 设置表单（插件详情页、账号设置对话框共用；插件详情页改版方案，用户 11-27 批）：按选项的 JSON Schema 自动生成，
 * 按用途分组（schema 的 x-section，组的先后照根上的 x-sections），所有组顺着往下排；目录点了跳到那一组。
 * 搜索按中文名或配置键找，只留匹配的项。每项显示中文名和一句说明，不显示英文键名。
 * 控件怎么表示默认值见 controls.tsx：框里直接放生效的值，灰色是和默认一样；只把改了的写进这一层。
 */
export function OptionsForm({ schema, inherited, official, value, onChange, slots = {}, extra = {}, layout = "page", disabled }: OptionsFormProps) {
  const [q, setQ] = React.useState("")
  const items = React.useMemo(() => flatten(schema), [schema])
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
    }, { rootMargin: "-64px 0px -55% 0px" })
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
    const base = official ? getAt(official, it.path) : parent
    return (
      <Field key={it.key} name={it.key} schema={it.schema} htmlFor={`opt-${it.key}`}
        compare={showCompare(it.schema) ? <CompareButton schema={it.schema} title={it.title} base={base} current={mergeValue(it.schema, parent, own)} /> : null}>
        {slots[it.key] ?? <Control id={`opt-${it.key}`} schema={it.schema} own={own} parent={parent} label={it.title} onChange={(v) => set(it, v)} disabled={disabled}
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
        <Card key={g.key} size="sm" data-section={g.key} className="scroll-mt-16">
          <CardHeader className="border-b"><CardTitle>{g.title}</CardTitle></CardHeader>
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
    <div ref={box} className="grid gap-6 md:grid-cols-[12rem_minmax(0,1fr)]">
      <aside className="flex flex-col gap-2 md:sticky md:top-16 md:self-start">
        {search}
        <nav aria-label="目录" className="flex flex-wrap gap-1 md:flex-col md:gap-0.5">
          {groups.map((g) => (
            <Button key={g.key} type="button" variant={active === g.key ? "secondary" : "ghost"} size="sm" className="justify-start"
              aria-current={active === g.key ? "true" : undefined} onClick={() => jump(g.key)}>{g.title}</Button>
          ))}
        </nav>
      </aside>
      {body}
    </div>
  )
}

/** 长文字、列表、表格这几种：旁边有“对比官方”按钮。 */
function showCompare(s: JSONSchema) {
  return !s["x-secret"] && diffShape(kindOf(s)) !== "value"
}

/** 一项：中文名、一句说明、右上角的“对比官方”、控件。 */
export function Field({ name, schema, children, htmlFor, compare }: { name: string; schema: JSONSchema; children: React.ReactNode; htmlFor?: string; compare?: React.ReactNode }) {
  if (kindOf(schema) === "bool") {
    // 开关照 shadcn 的横排写法：中文名和说明在左，开关在右，开关不拉宽
    return (
      <ShadField orientation="horizontal" className="justify-between gap-4" data-option={name}>
        <FieldContent className="gap-0.5">
          <FieldLabel htmlFor={htmlFor ?? `opt-${name}`}>{schema.title ?? name}</FieldLabel>
          {schema.description ? <FieldDescription className="text-xs">{schema.description}</FieldDescription> : null}
        </FieldContent>
        {children}
      </ShadField>
    )
  }
  return (
    <ShadField className="gap-1.5" data-option={name}>
      <div className="flex flex-wrap items-center gap-x-2">
        <FieldLabel htmlFor={htmlFor ?? `opt-${name}`}>{schema.title ?? name}</FieldLabel>
        {schema.description ? <FieldDescription className="text-xs">{schema.description}</FieldDescription> : null}
        {compare ? <span className="ml-auto">{compare}</span> : null}
      </div>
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
            <Field key={k} name={k} schema={s} htmlFor={`opt-${label}-${k}`}>
              <Control id={`opt-${label}-${k}`} schema={s} own={mine[k]} parent={theirs[k]} label={`${label} ${s.title ?? k}`} onChange={(v) => set(k, v)} disabled={disabled} />
            </Field>
          ))}
        </div>
      ) : null}
    </div>
  )
}
