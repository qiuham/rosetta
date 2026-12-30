import * as React from "react"
import { RefreshCwIcon } from "lucide-react"
import { toast } from "sonner"

import { ChangeList, changedItems, fillOriginals, OptionsForm, ordered, pruneLayer, type ChangedItem, type JSONSchema, type Layer } from "@/components/options-form"
import { PlatformIcon } from "@/components/platform-tag"
import { LoadError } from "@/components/states"
import { PageHeader } from "@/components/page-header"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { api, type Converter, type TypeDetail, type TypeItem, type TypeKind } from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { href, navigate, setLeaveGuard, useLocation } from "@/lib/router"
import { formatLabel, setTypes, useClients } from "@/lib/vendor"
import { cn } from "@/lib/utils"

/** 合并两个选项 Schema：同名结构递归合，枚举/预设/顺序取并集。 */
function mergeSchema(a: JSONSchema | undefined, b: JSONSchema | undefined): JSONSchema | undefined {
  if (!a) return b
  if (!b) return a
  const out: JSONSchema = { ...a }
  if (a.properties || b.properties) {
    const ps: Record<string, JSONSchema> = { ...(a.properties ?? {}) }
    for (const [k, v] of Object.entries(b.properties ?? {})) ps[k] = mergeSchema(ps[k], v) ?? v
    out.properties = ps
  }
  if (a.items || b.items) out.items = mergeSchema(a.items, b.items)
  if (a.enum || b.enum) {
    const vals = [...(a.enum ?? [])]
    const titles = [...(a["x-enum-titles"] ?? [])]
    for (const [i, v] of (b.enum ?? []).entries()) {
      if (!vals.includes(v)) { vals.push(v); titles.push(b["x-enum-titles"]?.[i] ?? String(v)) }
    }
    out.enum = vals
    if (titles.length) out["x-enum-titles"] = titles
  }
  const presets = [...(a["x-presets"] ?? [])]
  for (const x of b["x-presets"] ?? []) if (!presets.some((y) => JSON.stringify(y) === JSON.stringify(x))) presets.push(x)
  if (presets.length) out["x-presets"] = presets
  for (const k of ["x-order"] as const) {
    const vals = [...(a[k] ?? [])]
    for (const x of b[k] ?? []) if (!vals.includes(x)) vals.push(x)
    if (vals.length) out[k] = vals
  }
  return out
}

/** 平台设置把宿主的键和几个转换器的选项合成一张表单。 */
function schemaOf(d: TypeDetail): JSONSchema {
  const host = d.host_schema as JSONSchema
  const properties: Record<string, JSONSchema> = { ...(host.properties ?? {}) }
  const order = [...(host["x-order"] ?? [])]
  let sections = host["x-sections"]
  for (const c of d.converters) {
    const s = c.schema as JSONSchema
    sections ??= s["x-sections"]
    for (const [k, v] of ordered(s)) {
      if (k in properties) properties[k] = mergeSchema(properties[k], v) ?? v
      else { properties[k] = v; order.push(k) }
    }
  }
  return { type: "object", properties, "x-order": order, "x-sections": sections }
}

/** 合并默认值：跳过 null/undefined，同名对象递归合，其余保留先到的非空值。 */
function mergeDefaults(base: Layer, top: Layer): Layer {
  const out: Layer = { ...base }
  for (const [k, v] of Object.entries(top)) {
    if (v === null || v === undefined) continue
    const old = out[k]
    if (old && typeof old === "object" && !Array.isArray(old) && v && typeof v === "object" && !Array.isArray(v)) {
      out[k] = mergeDefaults(old as Layer, v as Layer)
    } else if (!(k in out) || old === null || old === "") {
      out[k] = v
    }
  }
  return out
}

/** 第 1 层默认值：宿主 schema 的默认值 + 各转换器默认值 + 唯一地址时的 base_url + 官方原文。 */
function defaultsOf(d: TypeDetail): Layer {
  let out: Layer = {}
  for (const [k, v] of Object.entries((d.host_schema as JSONSchema).properties ?? {})) {
    if (v.default !== undefined && v.default !== "") out[k] = v.default
  }
  for (const c of d.converters) out = mergeDefaults(out, (c.defaults ?? {}) as Layer)
  const urls = Object.values(d.type.base_urls ?? {})
  if (urls.length === 1) out.base_url = urls[0]
  let filled = out
  for (const c of d.converters) filled = fillOriginals(filled, c.originals as Layer | undefined)
  return filled
}

function typeItemOf(d: TypeDetail | null, list: TypeItem[], kind: TypeKind, name: string): TypeItem | undefined {
  return d?.type ?? list.find((t) => t.kind === kind && t.name === name)
}

/** 网关 → 接入设置：平台设置与客户端设置，左边类型列表、右边设置表单。 */
export function SettingsPage() {
  const loc = useLocation()
  const kind: TypeKind = loc.query.get("kind") === "client" ? "client" : "platform"
  const types = useLoad(api.types)
  const all = types.data?.types ?? []
  const list = all.filter((t) => t.kind === kind)
  const wanted = loc.query.get("type") ?? ""
  const selected = list.some((t) => t.name === wanted) ? wanted : list[0]?.name ?? ""
  React.useEffect(() => { if (types.data) setTypes(types.data.types) }, [types.data])

  const pick = (k: TypeKind, name?: string) => navigate(href("/settings", { kind: k === "client" ? "client" : undefined, type: name }), true)
  return (
    <>
      <PageHeader title="接入设置" description="平台和客户端设置" />
      <Tabs value={kind} onValueChange={(v) => pick(v as TypeKind)}>
        <TabsList variant="line" className="h-auto! w-full justify-start rounded-none border-b bg-transparent p-0">
          <TabsTrigger value="platform" className="h-9 flex-none px-3 group-data-horizontal/tabs:after:bottom-[-1px]">平台设置</TabsTrigger>
          <TabsTrigger value="client" className="h-9 flex-none px-3 group-data-horizontal/tabs:after:bottom-[-1px]">客户端设置</TabsTrigger>
        </TabsList>
      </Tabs>
      {types.error ? <LoadError message={types.error} onRetry={types.reload} /> : null}
      <div className="grid gap-6 md:grid-cols-[12rem_minmax(0,1fr)] md:gap-8">
        <aside className="flex flex-col gap-0.5 md:sticky md:top-16 md:self-start md:border-r md:border-border/60 md:pr-4" aria-label="类型">
          {types.loading && !types.data ? <Skeleton className="h-32 w-full" /> : null}
          {list.map((t) => (
            <button key={t.name} type="button" onClick={() => pick(kind, t.name)}
              className={cn("flex h-9 items-center gap-2.5 rounded-md px-2.5 text-left text-sm transition-colors",
                t.name === selected ? "bg-accent font-medium text-accent-foreground" : "text-muted-foreground hover:bg-accent/50 hover:text-foreground")}
              data-type-item={t.name}>
              <PlatformIcon platform={t} className="size-4" />
              <span className="min-w-0 truncate">{t.title}</span>
              {t.kind === "platform" && t.accounts ? (
                <span className={cn("ml-auto rounded-full px-1.5 py-0.5 text-[11px] leading-none tabular-nums",
                  t.name === selected ? "bg-background/80 text-foreground" : "text-muted-foreground")}>{t.accounts}</span>
              ) : null}
            </button>
          ))}
        </aside>
        <section className="min-w-0 max-w-4xl">
          <TypeSettingsPanel key={`${kind}:${selected}`} kind={kind} name={selected} all={all} onSaved={types.reload} />
        </section>
      </div>
    </>
  )
}

/** 一个类型的设置面板：读详情，读完把详情交给 SettingsEditor。 */
function TypeSettingsPanel({ kind, name, all, onSaved }: { kind: TypeKind; name: string; all: TypeItem[]; onSaved: () => void }) {
  const load = React.useCallback(async () => {
    if (!name) throw new Error("暂无可配置项")
    return api.typeDetail(kind, name)
  }, [kind, name])
  const detail = useLoad(load)
  const current = typeItemOf(detail.data, all, kind, name)
  return (
    <>
      {detail.error ? <LoadError message={detail.error} onRetry={detail.reload} /> : null}
      {detail.loading && !detail.data ? <Skeleton className="h-64 w-full" /> : null}
      {detail.data && current ? (
        <SettingsEditor key={`${kind}:${name}:${detail.data.settings.base}`} kind={kind} d={detail.data} item={current}
          onSaved={() => { detail.reload(); onSaved() }} />
      ) : null}
    </>
  )
}

/** 一个平台/客户端的设置编辑：保存先让后端检查（不写）→ 确认改动 → 写回 rosetta.yaml。 */
function SettingsEditor({ kind, d, item, onSaved }: { kind: TypeKind; d: TypeDetail; item: TypeItem; onSaved: () => void }) {
  const guard = useGuard()
  const clients = useClients()
  const simTitle = clients.find((c) => c.name === item.simulates)?.title ?? item.simulates
  const schema = React.useMemo(() => schemaOf(d), [d])
  const defaults = React.useMemo(() => defaultsOf(d), [d])
  const saved = React.useMemo(() => (d.settings.value ?? {}) as Layer, [d.settings.value])
  const [value, setValue] = React.useState<Layer>(saved)
  const [gen, setGen] = React.useState(0)
  const [busy, setBusy] = React.useState(false)
  const [confirm, setConfirm] = React.useState<ChangedItem[] | null>(null)
  const [leave, setLeave] = React.useState<(() => void) | null>(null)
  const [models, setModels] = React.useState(false)
  const multiFormat = kind === "platform" && item.formats.length > 1
  const baseUrls = React.useMemo(
    () => (item.formats ?? []).map((f) => [f, item.base_urls?.[f]] as const).filter((pair): pair is readonly [string, string] => Boolean(pair[1])),
    [item],
  )
  const formSchema = React.useMemo(() => {
    if (!multiFormat || !schema.properties?.base_url) return schema
    return {
      ...schema,
      properties: {
        ...schema.properties,
        base_url: {
          ...schema.properties.base_url,
          description: "留空按格式用默认地址；填写则统一覆盖所有格式",
          placeholder: "留空按格式默认",
        },
      },
    }
  }, [schema, multiFormat])
  const formExtra = React.useMemo(
    () => (multiFormat && baseUrls.length ? { connection: <DefaultAddresses items={baseUrls} /> } : undefined),
    [multiFormat, baseUrls],
  )
  const changes = React.useMemo(() => changedItems(schema, defaults, saved, value), [schema, defaults, saved, value])
  const dirty = changes.length
  const settings = () => pruneLayer(schema, value, defaults)

  React.useEffect(() => {
    if (!dirty) return
    const off = setLeaveGuard((go) => { setLeave(() => go); return true })
    const onUnload = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener("beforeunload", onUnload)
    return () => { off(); window.removeEventListener("beforeunload", onUnload) }
  }, [dirty])

  const review = async () => {
    setBusy(true)
    try {
      const res = await guard(() => api.saveSettings(kind, item.name, { settings: settings(), base: d.settings.base, confirm: false }))
      if (!res.diff) toast("没有修改")
      else setConfirm(changes)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally { setBusy(false) }
  }
  const write = async () => {
    setBusy(true)
    try {
      const res = await guard(() => api.saveSettings(kind, item.name, { settings: settings(), base: d.settings.base, confirm: true }))
      toast.success(res.written ? "已保存" : "没有修改")
      setConfirm(null)
      onSaved()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally { setBusy(false) }
  }
  const cancel = () => { setValue(saved); setGen((g) => g + 1) }
  return (
    <>
      <div className="mb-5 flex flex-wrap items-start justify-between gap-4 border-b pb-4">
        <div className="flex min-w-0 items-start gap-3">
          <span className="flex size-10 shrink-0 items-center justify-center rounded-lg border bg-card">
            <PlatformIcon platform={item} className="size-6" />
          </span>
          <div className="flex min-w-0 flex-col gap-1.5">
            <h2 className="text-xl font-semibold tracking-tight">{item.title}</h2>
            <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
              {item.formats.map((f) => <Badge key={f} variant="outline" className="h-5 rounded-md px-1.5 text-[11px] font-normal">{formatLabel(f)}</Badge>)}
              {[
                kind === "platform" ? (
                  <a key="accounts" className="hover:text-foreground hover:underline underline-offset-4" href={href("/accounts", { platform: item.name })}>
                    {item.accounts > 0 ? `${item.accounts} 个账号` : "添加账号"}
                  </a>
                ) : null,
                kind === "platform" && item.simulates ? <span key="sim">模拟 {simTitle}{item.client_version ? ` ${item.client_version}` : ""}</span> : null,
                item.new_models?.length ? <button key="models" type="button" className="text-amber-600 hover:underline dark:text-amber-400" onClick={() => setModels(true)}>{item.new_models.length} 个新模型</button> : null,
              ].filter(Boolean).map((node, i) => (
                <React.Fragment key={i}>
                  {item.formats.length || i > 0 ? <span aria-hidden className="text-border">·</span> : null}
                  {node}
                </React.Fragment>
              ))}
            </div>
            {kind === "client" ? <ClientPaths item={item} /> : null}
          </div>
        </div>
        {kind === "platform" && item.accounts > 0 ? (
          <Button size="sm" variant="outline" onClick={async () => { try { await guard(() => api.sync(item.name)); toast.success("已触发同步"); onSaved() } catch (err) { toast.error(err instanceof Error ? err.message : String(err)) } }}>
            <RefreshCwIcon data-icon="inline-start" />同步模型
          </Button>
        ) : null}
      </div>
      <p className="mb-4 text-xs text-muted-foreground">{kind === "platform" ? "平台默认值，账号未单独设置时生效" : "保存后对新请求生效"}</p>
      <OptionsForm key={gen} schema={formSchema} inherited={defaults} value={value} onChange={setValue} disabled={busy} extra={formExtra} />
      {dirty ? (
        <div className="sticky bottom-4 z-20 mt-4 flex items-center justify-between gap-3 rounded-lg border bg-background/95 px-4 py-2.5 shadow-lg backdrop-blur" data-slot="save-bar">
          <span className="flex items-center gap-2 text-sm"><span className="size-1.5 rounded-full bg-amber-500" aria-hidden /><span className="font-medium tabular-nums">{dirty}</span> 项未保存</span>
          <div className="flex gap-2">
            <Button variant="outline" size="sm" disabled={busy} onClick={cancel}>取消</Button>
            <Button size="sm" disabled={busy} onClick={() => void review()}>{busy ? <Spinner data-icon="inline-start" /> : null}保存</Button>
          </div>
        </div>
      ) : null}
      <Dialog open={confirm !== null} onOpenChange={(o) => { if (!o) setConfirm(null) }}>
        <DialogContent className="sm:max-w-3xl">
          <DialogHeader><DialogTitle>保存 {confirm?.length ?? 0} 项修改？</DialogTitle><DialogDescription>将写入 rosetta.yaml</DialogDescription></DialogHeader>
          {confirm ? <ChangeList changes={confirm} /> : null}
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirm(null)}>取消</Button>
            <Button disabled={busy} onClick={() => void write()}>{busy ? <Spinner data-icon="inline-start" /> : null}保存</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog open={leave !== null} onOpenChange={(o) => { if (!o) setLeave(null) }} title="放弃未保存的修改？" description={`${dirty} 项未保存`} confirmText="离开"
        onConfirm={async () => { const go = leave; setLeave(null); go?.() }} />
      <Dialog open={models} onOpenChange={setModels}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader><DialogTitle>新模型</DialogTitle><DialogDescription>同步清单中未收录的模型</DialogDescription></DialogHeader>
          <ul className="max-h-80 overflow-y-auto rounded-md border font-mono text-xs" aria-label="新模型">
            {(item.new_models ?? []).map((m) => <li key={m} className="border-t px-3 py-1.5 first:border-t-0">{m}</li>)}
          </ul>
        </DialogContent>
      </Dialog>
    </>
  )
}

/** 多格式平台的默认地址速查：地址留空时，各接口格式用这些地址。 */
function DefaultAddresses({ items }: { items: readonly (readonly [string, string])[] }) {
  return (
    <div className="rounded-lg border border-dashed bg-muted/30 px-3 py-2.5 text-xs" data-slot="default-addresses">
      <p className="mb-1.5 text-[11px] font-medium text-muted-foreground">留空时各格式默认地址</p>
      <div className="grid gap-1.5">
        {items.map(([format, url]) => (
          <div key={format} className="flex min-w-0 flex-col gap-0.5 sm:flex-row sm:items-baseline sm:gap-3">
            <span className="w-28 shrink-0 text-muted-foreground">{formatLabel(format)}</span>
            <code className="break-all font-mono text-[11px] text-foreground/80">{url}</code>
          </div>
        ))}
      </div>
    </div>
  )
}

/** 客户端现在接的地址：paths 列表。 */
function ClientPaths({ item }: { item: TypeItem }) {
  return (
    <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
      <span>接入地址</span>
      {item.paths.length ? item.paths.map((p) => <code key={p} className="rounded bg-muted px-1.5 py-0.5">{p}</code>) : <span>未设置</span>}
    </div>
  )
}

export type { Converter }
