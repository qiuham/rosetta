import * as React from "react"
import { ClipboardPasteIcon, FileJsonIcon, XIcon } from "lucide-react"

import { TableFrame } from "@/components/data-table"
import { PlatformTag } from "@/components/plugin-tag"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { DialogFooter } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Textarea } from "@/components/ui/textarea"
import { api, type ImportRow, type Plugin } from "@/api/client"
import type { useGuard } from "@/hooks/use-load"
import { cn } from "@/lib/utils"

/** 导入完的一个号（给结果页）。 */
export type Imported = { account: string; email: string; plan: string; updated: boolean }

type Source = { name: string; data: string }

/** 带过来的设置写进号的哪一项 → 网页上的叫法。 */
const toLabel: Record<string, string> = { note: "备注", proxy: "代理", priority: "优先级", max_concurrency: "并发数", headers: "请求头", options: "账号设置" }
const formatLabel: Record<string, string> = { rosetta: "rosetta", cpa: "CPA", sub2api: "sub2api" }

/** 文件内容转 base64（接口的 data）。 */
async function base64Of(buf: ArrayBuffer) {
  const bytes = new Uint8Array(buf)
  let s = ""
  for (let i = 0; i < bytes.length; i += 0x8000) s += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(s)
}
const textBase64 = (text: string) => base64Of(new TextEncoder().encode(text).buffer as ArrayBuffer)

const errText = (err: unknown) => (err instanceof Error ? err.message : String(err))

/** 一行的结果文字。 */
function resultText(r: ImportRow) {
  switch (r.action) {
    case "add": return "新增"
    case "update": return `更新 ${r.account}`
    case "skip": return `跳过：${r.reason ?? ""}`
    default: return `失败：${r.reason ?? ""}`
  }
}

/**
 * 加号对话框的“导入”一步（v2-import）：选文件（JSON 或 zip）或贴 JSON → 后端认出每个号、回预览（不写库）→
 * 预览表里改名、去掉不要的 → 确认后写库，表里换成结果。认三种格式：rosetta 凭据（插件用这次选的）、CPA 认证文件、sub2api 导出。
 */
export function ImportStep({ plugin, onBack, onChanged, onDone, guard }: {
  plugin: Plugin
  onBack: () => void
  /** 写了库：账号页重新读。 */
  onChanged: () => void
  onDone: (d: Imported[]) => void
  guard: ReturnType<typeof useGuard>
}) {
  const [sources, setSources] = React.useState<Source[]>([])
  const [names, setNames] = React.useState<Record<string, string>>({})
  const [previewNames, setPreviewNames] = React.useState<Record<string, string>>({})
  const [skip, setSkip] = React.useState<string[]>([])
  const [preview, setRows] = React.useState<ImportRow[] | null>(null)
  const [committed, setCommitted] = React.useState(false)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const [pasting, setPasting] = React.useState(false)
  const [paste, setPaste] = React.useState("")
  const fileRef = React.useRef<HTMLInputElement>(null)

  // 选的来源、去掉的行变了就重新预览（停手 300 毫秒后）；名称在输入框失焦或按回车时才提交预览，
  // 不在每改一个字时调接口（点“导入”时用当前的 names，不依赖预览结果）。
  React.useEffect(() => {
    if (committed || !sources.length) return
    let live = true
    const t = setTimeout(() => {
      setBusy(true)
      api.previewImport({ plugin: plugin.id, sources, names: previewNames, skip })
        .then((r) => { if (live) { setRows(r.rows); setError("") } })
        .catch((err: unknown) => { if (live) setError(errText(err)) })
        .finally(() => { if (live) setBusy(false) })
    }, 300)
    return () => { live = false; clearTimeout(t) }
  }, [sources, previewNames, skip, plugin.id, committed])

  const add = (more: Source[]) => setSources((s) => [...s.filter((x) => !more.some((m) => m.name === x.name)), ...more])
  const pick = async (files: FileList | null) => {
    if (!files) return
    add(await Promise.all([...files].map(async (f) => ({ name: f.name, data: await base64Of(await f.arrayBuffer()) }))))
  }
  const addPaste = async () => {
    const n = sources.filter((s) => s.name.startsWith("粘贴")).length
    add([{ name: n ? `粘贴 ${n + 1}` : "粘贴", data: await textBase64(paste) }])
    setPaste("")
    setPasting(false)
  }
  const commit = async () => {
    setBusy(true)
    setError("")
    try {
      const r = await guard(() => api.importAccounts({ plugin: plugin.id, sources, names, skip }))
      setRows(r.rows)
      setCommitted(true)
      onChanged()
    } catch (err) {
      setError(errText(err))
    } finally {
      setBusy(false)
    }
  }
  const toggle = (key: string, on: boolean) => setSkip((s) => (on ? s.filter((k) => k !== key) : [...s, key]))

  const rows = sources.length ? preview : null // 内容都去掉了，表也不显示
  const count = (a: ImportRow["action"]) => rows?.filter((r) => r.action === a).length ?? 0
  const todo = count("add") + count("update")
  const ok = (rows ?? []).filter((r) => r.action === "add" || r.action === "update")
  return (
    <div className="grid gap-4">
      {!committed ? (
        <div className="grid gap-2">
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="outline" size="sm" onClick={() => fileRef.current?.click()}><FileJsonIcon data-icon="inline-start" />选择文件</Button>
            <Button variant="outline" size="sm" onClick={() => setPasting((p) => !p)}><ClipboardPasteIcon data-icon="inline-start" />粘贴 JSON</Button>
            <span className="text-xs text-muted-foreground">JSON 或 zip，可多选</span>
            <input ref={fileRef} type="file" multiple accept=".json,.zip,application/json,application/zip" className="hidden" aria-label="凭证文件"
              onChange={(e) => { void pick(e.target.files); e.target.value = "" }} />
          </div>
          {pasting ? (
            <div className="grid gap-2">
              <Textarea aria-label="粘贴的 JSON" className="h-28 font-mono text-xs" placeholder='{"type":"sub2api-data","accounts":[…]}' value={paste} onChange={(e) => setPaste(e.target.value)} />
              <Button size="sm" className="justify-self-start" disabled={!paste.trim()} onClick={() => void addPaste()}>添加</Button>
            </div>
          ) : null}
          {sources.length ? (
            <div className="flex flex-wrap gap-1.5" aria-label="已选的内容">
              {sources.map((s) => (
                <Badge key={s.name} variant="outline" className="h-6 rounded-md pr-0.5 font-mono">
                  {s.name}
                  <Button variant="ghost" size="icon-xs" className="size-5" aria-label={`移除 ${s.name}`}
                    onClick={() => setSources((all) => all.filter((x) => x.name !== s.name))}><XIcon /></Button>
                </Badge>
              ))}
            </div>
          ) : null}
        </div>
      ) : null}

      {rows ? (
        <div className="grid gap-2">
          <p className="flex items-center gap-2 text-xs text-muted-foreground" role="status">
            {busy ? <Spinner className="size-3" /> : null}
            {committed ? "已导入：" : ""}新增 {count("add")} · 更新 {count("update")} · 跳过 {count("skip")} · 失败 {count("fail")}
          </p>
          <TableFrame>
            <Table className="min-w-[40rem]" aria-label={committed ? "导入结果" : "导入预览"}>
              <TableHeader className="bg-muted/50">
                <TableRow><TableHead className="w-8" /><TableHead>来源</TableHead><TableHead>平台</TableHead>
                  <TableHead>名称</TableHead><TableHead>结果</TableHead></TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((r) => {
                  // 能勾的行：会新增、会更新的，和用户去掉的；别的（失败、自动跳过的）不能勾。
                  const off = skip.includes(r.key)
                  const selectable = !committed && (r.action === "add" || r.action === "update" || off)
                  return (
                    <TableRow key={r.key} className="align-top" data-import-row={r.key}>
                      <TableCell>
                        <Checkbox aria-label={`导入 ${r.key}`} checked={selectable && !off}
                          disabled={!selectable} onCheckedChange={(v) => toggle(r.key, !!v)} />
                      </TableCell>
                      <TableCell className="max-w-48">
                        <span className="block truncate font-mono text-xs" title={r.key}>{r.key}</span>
                        <span className="text-xs text-muted-foreground">{[formatLabel[r.format], r.email].filter(Boolean).join(" · ")}</span>
                      </TableCell>
                      <TableCell>
                        {r.platform ? <PlatformTag platform={r.platform} /> : <span className="text-muted-foreground">-</span>}
                      </TableCell>
                      <TableCell>
                        {!committed && (r.action === "add" || names[r.key] !== undefined) ? (
                          <Input aria-label={`${r.key} 的名称`} className="h-7 w-40 font-mono text-xs"
                            value={names[r.key] ?? r.name}
                            onChange={(e) => setNames((n) => ({ ...n, [r.key]: e.target.value }))}
                            onBlur={() => setPreviewNames(names)}
                            onKeyDown={(e) => { if (e.key === "Enter" && !e.nativeEvent.isComposing) e.currentTarget.blur() }} />
                        ) : <span className="font-mono text-xs">{r.name || "-"}</span>}
                      </TableCell>
                      <TableCell className="text-xs whitespace-normal">
                        <span className={cn("break-words", r.action === "fail" && "text-destructive", r.action === "skip" && "text-muted-foreground")}>{resultText(r)}</span>
                        {r.carried.length ? <p className="text-muted-foreground">保留：{[...new Set(r.carried.map((c) => toLabel[c.to] ?? c.to))].join("、")}</p> : null}
                        {r.dropped.length ? (
                          <p className="text-muted-foreground">未保留：{r.dropped.map((d) => `${d.field}：${d.reason}`).join("、")}</p>
                        ) : null}
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
            </Table>
          </TableFrame>
        </div>
      ) : busy ? <p className="flex items-center gap-2 text-xs text-muted-foreground"><Spinner className="size-3" />读取中…</p> : null}

      {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
      <DialogFooter>
        {!committed ? <Button variant="outline" onClick={onBack}>上一步</Button> : null}
        {!committed ? (
          <Button disabled={busy || todo === 0} onClick={() => void commit()}>{busy ? <Spinner data-icon="inline-start" /> : null}导入 {todo} 个</Button>
        ) : (
          <Button disabled={ok.length === 0} onClick={() => onDone(ok.map((r) => ({ account: r.account, email: r.email, plan: "", updated: r.action === "update" })))}>下一步</Button>
        )}
      </DialogFooter>
    </div>
  )
}
