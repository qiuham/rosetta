import * as React from "react"
import { ChevronLeftIcon, ChevronRightIcon, EllipsisIcon, PencilIcon, RefreshCwIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/confirm-dialog"
import { ChangeList, changedItems, fillOriginals, OptionsForm, ordered, pruneLayer, type ChangedItem, type JSONSchema, type Layer } from "@/components/options-form"
import { AuthTag, HarnessTag, PlatformIcon, PlatformTag } from "@/components/plugin-tag"
import { conflictText, versionOf } from "@/components/plugins/format"
import { PluginID } from "@/components/plugins/plugin-id"
import { ClientVersion, PluginStatus } from "@/components/plugins/plugin-views"
import { LoadError } from "@/components/states"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Field, FieldDescription, FieldError, FieldLabel, FieldLegend, FieldSet } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { api, type AuthKind, type PluginChange, type PluginDetail, type PluginState } from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { reloadHarnesses, useHarnesses } from "@/lib/harness"
import { href, navigate, setLeaveGuard } from "@/lib/router"

/** 插件的选项清单：插件设置里宿主的键（地址、数 token）加上它的转换器的选项（几个转换器共用插件设置，合在一起）。 */
function schemaOf(d: PluginDetail): JSONSchema {
  const host = d.host_schema as JSONSchema
  const properties: Record<string, JSONSchema> = { ...host.properties }
  const order = [...(host["x-order"] ?? [])]
  let sections = host["x-sections"]
  for (const c of d.converters) {
    const s = c.schema as JSONSchema
    sections ??= s["x-sections"]
    for (const [k, v] of ordered(s)) {
      if (k in properties) continue
      properties[k] = v
      order.push(k)
    }
  }
  return { type: "object", properties, "x-order": order, "x-sections": sections }
}

/**
 * 默认值：宿主的键照 host_schema 的 default（空的不算）；转换器的默认值合在一起（同 schemaOf，先到先用）；地址是插件的默认地址（只有一种格式时）；
 * 空着的长文字填上官方原文（几个转换器的 originals 合在一起）。
 */
function defaultsOf(d: PluginDetail): Layer {
  const out: Layer = {}
  for (const [k, v] of Object.entries((d.host_schema as JSONSchema).properties ?? {})) if (v.default !== undefined && v.default !== "") out[k] = v.default
  for (const c of d.converters) for (const [k, v] of Object.entries(c.defaults)) if (!(k in out)) out[k] = v
  const urls = Object.values(d.plugin?.base_urls ?? {})
  if (urls.length === 1) out.base_url = urls[0] // 只有一种格式的插件才有一个插件层的默认地址；几种格式的按号的格式取，这里不填
  let filled = out
  for (const c of d.converters) filled = fillOriginals(filled, c.originals)
  return filled
}

/**
 * 第二级：插件详情（插件详情页改版方案，用户 11-27 批）。页头：返回、名称和状态、Plugin ID 一行（能复制）、
 * 平台标签和认证方式标签、版本、模拟客户端和最新版（落后标黄）、新模型数（点开看清单）、账号数；描述空就不显示；
 * 右边“检查更新”“编辑”“更多”（卸载）。下面左边目录、右边设置（按组顺着排），改了以后底下吸底一条“N 项未保存”。
 * 只管插件这一层（11-26 用户定）；账号的设置在账号页改。id 是插件编号。
 */
export function PluginDetailPage({ id }: { id: string }) {
  const detail = useLoad(React.useCallback(() => api.plugin(id), [id]))
  const [editing, setEditing] = React.useState(false)
  const d = detail.data
  // 编进程序了才能改设置：上游插件有插件说明（plugin），客户端插件有它的客户端转换器。
  const ready = Boolean(d?.plugin || (d?.state?.kind === "client" && d.converters.length > 0))
  return (
    <>
      <Header id={id} d={d ?? null} onEdit={() => setEditing(true)} onReload={detail.reload} />
      {d?.plugin ? (
        <EditDialog key={`${editing}`} open={editing} onOpenChange={setEditing} d={d}
          onDone={() => { setEditing(false); detail.reload() }} />
      ) : null}
      {d?.state?.kind === "client" ? (
        <ClientEditDialog key={`c${editing}`} open={editing} onOpenChange={setEditing} id={id} s={d.state}
          onDone={() => { setEditing(false); detail.reload(); void reloadHarnesses() }} />
      ) : null}
      {detail.error ? <LoadError message={detail.error} onRetry={detail.reload} /> : null}
      {detail.loading && !d ? <Skeleton className="h-64 w-full" /> : null}
      {d ? (
        ready ? <SettingsEditor key={d.settings.base} id={id} d={d} onSaved={detail.reload} />
          : <p className="text-sm text-muted-foreground">安装完成后才能修改</p>
      ) : null}
    </>
  )
}

/** 页头的一项小字，项之间用“·”隔开。 */
function Dot() {
  return <span aria-hidden className="text-muted-foreground/60">·</span>
}

/** 页头。 */
function Header({ id, d, onEdit, onReload }: { id: string; d: PluginDetail | null; onEdit: () => void; onReload: () => void }) {
  const guard = useGuard()
  const p = d?.plugin
  const s = d?.state
  const client = s?.kind === "client" // 客户端插件：没有平台、认证方式、模型、账号
  const name = p?.name || s?.name || id
  const note = p?.note || s?.note || ""
  const pfs = p?.platforms ?? []
  const version = s ? versionOf(s).main : ""
  const [checking, setChecking] = React.useState(false)
  const [models, setModels] = React.useState(false)
  const [removing, setRemoving] = React.useState(false)
  const check = async () => {
    setChecking(true)
    try {
      const { rows } = await guard(() => api.checkUpdates())
      const mine = rows.find((r) => r.client === s?.client)
      if (mine?.error) toast.error(`检查更新失败：${mine.error}`)
      else if (mine?.latest && mine.latest !== mine.ours) toast.success(`有新版本 ${mine.latest}`)
      else toast.success("已是最新版本")
      onReload()
    } catch (err) {
      toast.error(`检查更新失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setChecking(false)
    }
  }
  return (
    <div className="flex flex-col gap-3" data-slot="plugin-header">
      <a href={href("/plugins")} className="inline-flex w-fit items-center gap-0.5 text-sm text-muted-foreground hover:text-foreground">
        <ChevronLeftIcon className="size-4" />插件
      </a>
      <div className="flex flex-col gap-3 md:flex-row md:items-start md:justify-between">
        <div className="flex min-w-0 flex-col gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <h1 className="text-2xl font-semibold tracking-tight">{name}</h1>
            {s ? <PluginStatus status={s.status} /> : null}
          </div>
          <PluginID id={id} className="self-start" />
          <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5 text-sm" data-slot="plugin-info">
            {pfs.map((pf) => <PlatformTag key={pf.name} platform={pf.name} />)}
            {client ? (s?.harnesses ?? []).map((h) => <HarnessTag key={h} harness={h} />) : null}
            {(p?.auths ?? []).map((a) => <AuthTag key={a} auth={a} />)}
            {version ? <><span className={pfs.length || p?.auths?.length || s?.harnesses?.length ? "ml-1 text-muted-foreground" : "text-muted-foreground"}>版本 <span className="text-foreground tabular-nums" data-plugin-version>{version}</span></span></> : null}
            {s?.client ? <><Dot /><span className="text-muted-foreground">模拟</span><ClientVersion row={s} /></> : null}
            {p?.new_models?.length ? (
              <><Dot /><button type="button" className="text-amber-600 hover:underline dark:text-amber-400" onClick={() => setModels(true)} data-new-models={p.new_models.length}>
                {p.new_models.length} 个新模型
              </button></>
            ) : null}
            {d && !client ? (
              <><Dot /><a className="inline-flex items-center text-muted-foreground tabular-nums hover:text-foreground hover:underline"
                href={href("/accounts", pfs.length === 1 ? { platform: pfs[0].name } : {})}>{d.accounts} 个账号<ChevronRightIcon className="size-3.5" /></a></>
            ) : null}
          </div>
          {note ? <p className="max-w-3xl text-sm text-muted-foreground" data-slot="plugin-note">{note}</p> : null}
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">
          {s?.client ? (
            <Button size="sm" variant="outline" disabled={checking} onClick={() => void check()}>
              {checking ? <Spinner data-icon="inline-start" /> : <RefreshCwIcon data-icon="inline-start" />}检查更新
            </Button>
          ) : null}
          <Button size="sm" variant="outline" disabled={!p && !client} onClick={onEdit}><PencilIcon data-icon="inline-start" />编辑</Button>
          <DropdownMenu>
            <DropdownMenuTrigger render={<Button variant="outline" size="sm" aria-label={`${name} 的更多操作`} disabled={!s} />}>
              <EllipsisIcon data-icon="inline-start" />更多
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className="min-w-32">
              <DropdownMenuItem variant="destructive" disabled={s?.removed} onClick={() => setRemoving(true)}><Trash2Icon />卸载</DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
      </div>
      <Dialog open={models} onOpenChange={setModels}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>新模型</DialogTitle>
            <DialogDescription>账号已同步、模型目录里没有</DialogDescription>
          </DialogHeader>
          <ul className="max-h-80 overflow-y-auto rounded-md border font-mono text-xs" aria-label="新模型">
            {(p?.new_models ?? []).map((m) => <li key={m} className="border-t px-3 py-1.5 first:border-t-0">{m}</li>)}
          </ul>
        </DialogContent>
      </Dialog>
      <ConfirmDialog open={removing} onOpenChange={setRemoving} title={`卸载 ${name}？`} confirmText="卸载" description="有账号在用时不能卸载"
        onConfirm={async () => {
          try {
            await guard(() => api.removePlugin(id))
          } catch (err) {
            throw new Error(conflictText(err))
          }
          toast.success(`正在卸载 ${name}`)
          navigate(href("/plugins"))
        }} />
    </div>
  )
}

const authTitle: Record<AuthKind, string> = { oauth: "OAuth", apikey: "API Key" }

/**
 * 编辑插件：名称、描述、适用平台（从平台目录多选，GET /platforms）、认证方式（只能从插件实现了的里勾，supported_auths）。
 * 只交改了的项（PATCH /plugins/{id}）；去掉的平台有账号在用时显示后端的原因。
 */
function EditDialog({ open, onOpenChange, d, onDone }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  d: PluginDetail
  onDone: () => void
}) {
  const guard = useGuard()
  const p = d.plugin!
  const catalog = useLoad(api.platforms)
  const [name, setName] = React.useState(p.name)
  const [note, setNote] = React.useState(p.note)
  const [picked, setPicked] = React.useState<string[]>(p.platforms.map((x) => x.name))
  const [auths, setAuths] = React.useState<AuthKind[]>(p.auths)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const all = catalog.data?.platforms ?? p.platforms
  const supported = p.supported_auths ?? p.auths
  const before = p.platforms.map((x) => x.name)
  const ch: PluginChange = {}
  if (name.trim() !== p.name) ch.name = name
  if (note.trim() !== p.note) ch.note = note
  // 按平台目录、实现了的先后交（勾选的先后不算改动）。
  const ordered = all.map((x) => x.name).filter((n) => picked.includes(n))
  if (ordered.join() !== before.join()) ch.platforms = ordered
  const authList = supported.filter((a) => auths.includes(a))
  if (authList.join() !== p.auths.join()) ch.auths = authList
  const toggle = (n: string, on: boolean) => setPicked((s) => on ? [...s, n] : s.filter((x) => x !== n))
  const save = async () => {
    setBusy(true)
    setError("")
    try {
      await guard(() => api.updatePlugin(p.id, ch))
      toast.success("已保存")
      onDone()
    } catch (err) {
      setError(conflictText(err))
    } finally {
      setBusy(false)
    }
  }
  const box = "flex cursor-pointer items-center gap-2 rounded-md border px-2.5 py-2 text-sm hover:bg-muted/50 has-data-checked:border-primary/60 has-data-checked:bg-primary/5"
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>编辑插件</DialogTitle>
        </DialogHeader>
        <form className="flex flex-col gap-5" onSubmit={(e) => { e.preventDefault(); void save() }}>
          <Field>
            <FieldLabel htmlFor="plugin-name">名称</FieldLabel>
            <Input id="plugin-name" autoFocus maxLength={32} value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <Field>
            <FieldLabel htmlFor="plugin-note">描述</FieldLabel>
            <Textarea id="plugin-note" className="min-h-20" maxLength={200} value={note} onChange={(e) => setNote(e.target.value)} />
          </Field>
          <FieldSet>
            <FieldLegend variant="label">适用平台</FieldLegend>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-3" role="group" aria-label="适用平台">
              {all.map((pf) => (
                <label key={pf.name} data-platform-option={pf.name} className={box}>
                  <Checkbox checked={picked.includes(pf.name)} onCheckedChange={(v) => toggle(pf.name, v === true)} aria-label={pf.title} />
                  <PlatformIcon platform={pf} />
                  <span className="truncate">{pf.title}</span>
                </label>
              ))}
            </div>
          </FieldSet>
          <FieldSet>
            <FieldLegend variant="label">认证方式</FieldLegend>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-3" role="group" aria-label="认证方式">
              {supported.map((a) => (
                <label key={a} data-auth-option={a} className={box}>
                  <Checkbox checked={auths.includes(a)} aria-label={authTitle[a]}
                    onCheckedChange={(v) => setAuths((s) => v === true ? [...s, a] : s.filter((x) => x !== a))} />
                  <span>{authTitle[a]}</span>
                </label>
              ))}
            </div>
            <FieldDescription className="text-xs">未勾选的方式添加账号时不出现</FieldDescription>
          </FieldSet>
          {error ? <FieldError className="break-words">{error}</FieldError> : null}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
            <Button type="submit" disabled={busy || !name.trim() || picked.length === 0 || authList.length === 0 || Object.keys(ch).length === 0}>
              {busy ? <Spinner data-icon="inline-start" /> : null}保存
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 编辑客户端插件：名称、描述、适用客户端（从客户端目录多选，GET /harnesses；用户 11-30 定，和上游插件的适用平台对称）。
 * 只交改了的项（PATCH /plugins/{id}）。
 */
function ClientEditDialog({ open, onOpenChange, id, s, onDone }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  id: string
  s: PluginState
  onDone: () => void
}) {
  const guard = useGuard()
  const all = useHarnesses()
  const [name, setName] = React.useState(s.name)
  const [note, setNote] = React.useState(s.note)
  const [picked, setPicked] = React.useState<string[]>(s.harnesses)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const ch: PluginChange = {}
  if (name.trim() !== s.name) ch.name = name
  if (note.trim() !== s.note) ch.note = note
  const ordered = all.map((h) => h.name).filter((n) => picked.includes(n)) // 按目录的先后交
  if (ordered.join() !== s.harnesses.join()) ch.harnesses = ordered
  const save = async () => {
    setBusy(true)
    setError("")
    try {
      await guard(() => api.updatePlugin(id, ch))
      toast.success("已保存")
      onDone()
    } catch (err) {
      setError(conflictText(err))
    } finally {
      setBusy(false)
    }
  }
  const box = "flex cursor-pointer items-center gap-2 rounded-md border px-2.5 py-2 text-sm hover:bg-muted/50 has-data-checked:border-primary/60 has-data-checked:bg-primary/5"
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>编辑插件</DialogTitle>
        </DialogHeader>
        <form className="flex flex-col gap-5" onSubmit={(e) => { e.preventDefault(); void save() }}>
          <Field>
            <FieldLabel htmlFor="plugin-name">名称</FieldLabel>
            <Input id="plugin-name" autoFocus maxLength={32} value={name} onChange={(e) => setName(e.target.value)} />
          </Field>
          <Field>
            <FieldLabel htmlFor="plugin-note">描述</FieldLabel>
            <Textarea id="plugin-note" className="min-h-20" maxLength={200} value={note} onChange={(e) => setNote(e.target.value)} />
          </Field>
          <FieldSet>
            <FieldLegend variant="label">适用客户端</FieldLegend>
            <div className="grid grid-cols-2 gap-2 sm:grid-cols-3" role="group" aria-label="适用客户端">
              {all.map((h) => (
                <label key={h.name} data-harness-option={h.name} className={box}>
                  <Checkbox checked={picked.includes(h.name)} aria-label={h.title}
                    onCheckedChange={(v) => setPicked((x) => v === true ? [...x, h.name] : x.filter((n) => n !== h.name))} />
                  <PlatformIcon platform={h} />
                  <span className="truncate">{h.title}</span>
                </label>
              ))}
            </div>
            <FieldDescription className="text-xs">请求记录按 User-Agent 认是哪个客户端</FieldDescription>
          </FieldSet>
          {error ? <FieldError className="break-words">{error}</FieldError> : null}
          <DialogFooter>
            <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>取消</Button>
            <Button type="submit" disabled={busy || !name.trim() || ordered.length === 0 || Object.keys(ch).length === 0}>
              {busy ? <Spinner data-icon="inline-start" /> : null}保存
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 设置：左边目录、右边按组排的设置（OptionsForm），默认值是第 1 层默认值（官方原文填进空着的长文字）。
 * 改了以后底下吸底一条“N 项未保存 [取消] [保存]”；离开页面时有未保存的要确认。
 * 保存：先让后端检查（不写），过了显示这次相对上次保存改了哪几项（每项一个 diff），确认后写进 rosetta.yaml，只写和默认不一样的。
 * 草稿只在打开时取一次：写入后调用方换 key（rosetta.yaml 的 sha256）重建它。
 */
function SettingsEditor({ id, d, onSaved }: { id: string; d: PluginDetail; onSaved: () => void }) {
  const guard = useGuard()
  const saved = React.useMemo(() => (d.settings.value ?? {}) as Layer, [d.settings.value])
  const defaults = React.useMemo(() => defaultsOf(d), [d])
  const schema = React.useMemo(() => schemaOf(d), [d])
  const [value, setValue] = React.useState<Layer>(saved)
  const [gen, setGen] = React.useState(0) // 取消时重建表单（控件里正在打的字一起清掉）
  const [busy, setBusy] = React.useState(false)
  const [confirm, setConfirm] = React.useState<ChangedItem[] | null>(null)
  const [leave, setLeave] = React.useState<(() => void) | null>(null)
  const changes = React.useMemo(() => changedItems(schema, defaults, saved, value), [schema, defaults, saved, value])
  const dirty = changes.length
  const settings = () => pruneLayer(schema, value, defaults)

  // 有未保存的：网页内换页先问；关页、刷新由浏览器问。
  React.useEffect(() => {
    if (!dirty) return
    const off = setLeaveGuard((go) => { setLeave(() => go); return true })
    const onUnload = (e: BeforeUnloadEvent) => e.preventDefault()
    window.addEventListener("beforeunload", onUnload)
    return () => {
      off()
      window.removeEventListener("beforeunload", onUnload)
    }
  }, [dirty])

  /** 保存第一步：后端检查（不写）。检查不过直接报错；过了打开确认框。 */
  const review = async () => {
    setBusy(true)
    try {
      const res = await guard(() => api.saveSettings(id, { settings: settings(), base: d.settings.base, confirm: false }))
      if (!res.diff) toast("没有修改")
      else setConfirm(changes)
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  /** 保存第二步：确认后写入。 */
  const write = async () => {
    setBusy(true)
    try {
      const res = await guard(() => api.saveSettings(id, { settings: settings(), base: d.settings.base, confirm: true }))
      toast.success(res.written ? "已保存" : "没有修改")
      setConfirm(null)
      onSaved()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const cancel = () => {
    setValue(saved)
    setGen((g) => g + 1)
  }
  return (
    <>
      <OptionsForm key={gen} schema={schema} inherited={defaults} value={value} onChange={setValue} disabled={busy} />
      {dirty ? (
        <div className="sticky bottom-4 z-20 flex items-center justify-between gap-3 rounded-lg border bg-background/95 px-4 py-2.5 shadow-lg backdrop-blur" data-slot="save-bar">
          <span className="text-sm"><span className="font-medium tabular-nums">{dirty}</span> 项未保存</span>
          <div className="flex gap-2">
            <Button variant="outline" size="sm" disabled={busy} onClick={cancel}>取消</Button>
            <Button size="sm" disabled={busy} onClick={() => void review()}>{busy ? <Spinner data-icon="inline-start" /> : null}保存</Button>
          </div>
        </div>
      ) : null}
      <Dialog open={confirm !== null} onOpenChange={(o) => { if (!o) setConfirm(null) }}>
        <DialogContent className="sm:max-w-3xl">
          <DialogHeader>
            <DialogTitle>保存 {confirm?.length ?? 0} 项修改？</DialogTitle>
          </DialogHeader>
          {confirm ? <ChangeList changes={confirm} /> : null}
          <DialogFooter>
            <Button variant="outline" onClick={() => setConfirm(null)}>取消</Button>
            <Button disabled={busy} onClick={() => void write()}>{busy ? <Spinner data-icon="inline-start" /> : null}保存</Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog open={leave !== null} onOpenChange={(o) => { if (!o) setLeave(null) }}
        title="放弃未保存的修改？" description={`${dirty} 项未保存`} confirmText="离开"
        onConfirm={async () => { const go = leave; setLeave(null); go?.() }} />
    </>
  )
}
