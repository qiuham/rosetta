import * as React from "react"
import { CopyIcon, ExternalLinkIcon, LogInIcon, RefreshCwIcon } from "lucide-react"
import { toast } from "sonner"

import { LoadError } from "@/components/states"
import { AuthTag, BillingTag, PlatformTag, PresetTag } from "@/components/platform-tag"
import { TableFrame } from "@/components/data-table"
import { Badge } from "@/components/ui/badge"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Textarea } from "@/components/ui/textarea"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Skeleton } from "@/components/ui/skeleton"
import { Spinner } from "@/components/ui/spinner"
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { AccountForm } from "@/components/accounts/account-form"
import { ChangeList, changedItems, fillOriginals, inheritedOf, pruneLayer, type JSONSchema, type Layer } from "@/components/options-form"
import { changesOf, draftOf, type AccountDraft, type Change } from "@/components/accounts/draft"
import { api, type Account, type AccountUpdate, type Credential, type CredentialAuthorizeStarted, type Problem } from "@/api/client"
import { converterOf, usePlatformDetail } from "@/components/accounts/platform"
import { formatLabel, platformDoc, platformLabel } from "@/lib/vendor"
import { inferenceIsOAuth, inferenceKind } from "@/components/accounts/model"
import { href } from "@/lib/router"
import { useGuard, useLoad } from "@/hooks/use-load"
import { credentialText, formatShort, formatTime } from "@/lib/format"

export type SettingsTab = "basic" | "models" | "credential"

/**
 * “平台默认设置”：到接入设置页的这个平台（第 2 层），号的设置里空着的项用它的值。
 * 账号页标签栏选中一个平台时、号的设置对话框里各一个；在对话框里点它先把对话框关掉再走。
 */
export function PlatformSettingsLink({ platform, className, onLeave }: { platform: string; className?: string; onLeave?: () => void }) {
  return (
    <Button variant="link" size="xs" className={className} nativeButton={false} onClick={onLeave}
      render={<a href={href("/settings", { kind: "platform", type: platform })} />}>平台设置</Button>
  )
}

/**
 * 一个非推理 OAuth 凭据槽位的授权（例百炼阿里云回调方式、MiniMax 设备码方式）：
 * 开始授权 → 在浏览器里授权 → 粘贴回调 URL 或点“完成授权”轮询 → 保存；可解除授权。
 * 槽位的名字、用途、授权方式和是否已配置都由后端 credentials[] 给，网页不按平台或槽位名写分支。
 */
function CredentialAuthorizeSection({ account: a, slot, onSaved }: { account: Account; slot: Credential; onSaved: () => void }) {
  const guard = useGuard()
  const provider = slot.title
  const purpose = slot.purpose || "查询订阅信息"
  const [started, setStarted] = React.useState<CredentialAuthorizeStarted | null>(null)
  const [callback, setCallback] = React.useState("")
  const [hint, setHint] = React.useState("")
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const start = async () => {
    setBusy(true)
    setError("")
    setHint("")
    try {
      setCallback("")
      setStarted(await guard(() => api.credentialAuthorize(a.id, slot.slot)))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const finish = async () => {
    if (!started) return
    const device = started.flow === "device"
    setBusy(true)
    setError("")
    setHint("")
    try {
      const r = await guard(() => api.credentialFinish(a.id, slot.slot, device ? { state: started.state } : { callback: callback.trim() }))
      if (device && r.pending) {
        setHint(`还没在 ${provider} 页面确认授权，确认后再点“完成授权”`)
        return
      }
      toast.success(`已授权${provider}`)
      setStarted(null)
      setCallback("")
      onSaved()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const clear = async () => {
    setBusy(true)
    setError("")
    try {
      await guard(() => api.credentialDelete(a.id, slot.slot))
      toast.success("已解除授权")
      setStarted(null)
      setCallback("")
      setHint("")
      onSaved()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const copy = async () => {
    if (!started) return
    try {
      await navigator.clipboard.writeText(started.url)
      toast.success("已复制")
    } catch {
      toast.error("复制失败")
    }
  }
  const configured = slot.configured
  return (
    <div className="rounded-md border p-3 text-sm" data-slot="credential-authorize" data-credential-slot={slot.slot}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <div className="font-medium">{provider} 授权</div>
          <div className="text-xs text-muted-foreground">{configured ? `已授权，可${purpose}` : `${slot.missing || `需要授权${provider}`}，才能${purpose}`}</div>
        </div>
        <div className="flex gap-2">
          {slot.can_authorize ? (
            <Button size="sm" variant={configured ? "outline" : "default"} disabled={busy} onClick={() => void start()}>
              <LogInIcon data-icon="inline-start" />{configured ? "重新授权" : `授权${provider}`}
            </Button>
          ) : null}
          {slot.can_remove ? <Button size="sm" variant="ghost" disabled={busy} onClick={() => void clear()}>解除授权</Button> : null}
        </div>
      </div>
      {started ? (
        <div className="mt-3 grid gap-3">
          {started.flow === "device" ? (
            <ol className="grid gap-2 text-xs">
              <li className="grid gap-2">
                <span><b>1.</b> 打开授权页，在 {provider} 页面登录并确认授权
                  {started.user_code ? <>（用户码 <code className="font-mono">{started.user_code}</code>）</> : null}
                </span>
                <div className="flex flex-wrap gap-2">
                  <Button size="xs" nativeButton={false} render={<a href={started.url} target="_blank" rel="noreferrer" />}>
                    <ExternalLinkIcon data-icon="inline-start" />打开链接
                  </Button>
                  <Button size="xs" variant="outline" onClick={() => void copy()}><CopyIcon data-icon="inline-start" />复制链接</Button>
                </div>
              </li>
              <li><b>2.</b> 确认后回到这里点“完成授权”；还没确认时会提示稍后再试</li>
            </ol>
          ) : (
            <ol className="grid gap-2 text-xs">
              <li className="grid gap-2">
                <span><b>1.</b> 打开授权页完成登录（跳到回调地址打不开是正常的）</span>
                <div className="flex flex-wrap gap-2">
                  <Button size="xs" nativeButton={false} render={<a href={started.url} target="_blank" rel="noreferrer" />}>
                    <ExternalLinkIcon data-icon="inline-start" />打开链接
                  </Button>
                  <Button size="xs" variant="outline" onClick={() => void copy()}><CopyIcon data-icon="inline-start" />复制链接</Button>
                </div>
              </li>
              <li className="grid gap-2">
                <span><b>2.</b> 复制浏览器地址栏里的完整回调 URL，粘贴到这里</span>
                <Textarea className="h-16 font-mono text-xs" placeholder="http://127.0.0.1:12345/oauth/callback?code=…&state=…"
                  value={callback} onChange={(e) => setCallback(e.target.value)} />
              </li>
            </ol>
          )}
          <div className="flex gap-2">
            <Button size="sm" disabled={busy || (started.flow !== "device" && !callback.trim())} onClick={() => void finish()}>
              {busy ? <Spinner data-icon="inline-start" /> : null}完成授权
            </Button>
            <Button size="sm" variant="ghost" onClick={() => { setStarted(null); setCallback(""); setHint(""); setError("") }}>取消</Button>
          </div>
        </div>
      ) : null}
      {hint ? <p className="mt-2 text-xs break-words text-muted-foreground">{hint}</p> : null}
      {error ? <p className="mt-2 text-xs break-words text-destructive">{error}</p> : null}
    </div>
  )
}

/**
 * “设置”标签：和加号第 3 步同一套表单（AccountForm），平台和认证方式只读（建号后不能改），旁边一个链接去改平台的默认设置；
 * 空着的项用上一层（平台设置、默认值）的值。选项说明按需读平台详情（usePlatformDetail）。
 * 保存：先查（POST /accounts/check，和 PATCH 同一套检查），不过就不写；过了显示改了哪几项（改前、改后），确认后才 PATCH，
 * 只发改了的项。
 */
function SettingsTab({ account: a, onSaved, onLeave }: { account: Account; onSaved: (newID?: string) => void; onLeave: () => void }) {
  const guard = useGuard()
  const { detail, error: detailError, retry } = usePlatformDetail(a.platform)
  const [draft, setDraft] = React.useState<AccountDraft>(() => draftOf(a))
  const [problems, setProblems] = React.useState<Problem[]>([])
  const [confirm, setConfirm] = React.useState<{ patch: AccountUpdate; changes: Change[]; removed: string[] } | null>(null)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const type = platformDoc(a.platform)
  if (!type) return <p className="text-sm text-muted-foreground">平台 {platformLabel(a.platform) || "-"} 不可用</p>
  if (!detail) return detailError ? <LoadError message={detailError} onRetry={retry} /> : <Skeleton className="h-40 w-full" />
  const converter = converterOf(detail, a.auth, draft.format)
  const schema = converter?.schema as JSONSchema | undefined
  const inherited: Layer = fillOriginals(inheritedOf(schema, converter?.defaults, detail.settings.value), converter?.originals)
  // 设置项（options）改了哪几项：每项一个 diff，和平台设置页的保存确认框同一种样子。
  const optionChanges = confirm && schema ? changedItems(schema, inherited, a.settings ?? {}, draft.options) : []
  const review = async () => {
    setError("")
    // 表单里改的：只留和上一层（平台设置、默认值）不一样的
    const clean = schema ? { ...draft, options: pruneLayer(schema, draft.options, inherited) } : draft
    const d = changesOf(a, clean)
    if (d.changes.length === 0) {
      toast("没有修改")
      return
    }
    setBusy(true)
    try {
      const { id: newId, ...settings } = d.patch
      const r = await guard(() => api.checkAccount({ id: a.id, ...(newId !== undefined ? { new_id: newId } : {}), ...settings }))
      setProblems(r.problems)
      if (r.ok) {
        const newProps = (converter?.schema as JSONSchema | undefined)?.properties ?? {}
        const removed = Object.keys(a.settings ?? {}).filter((k) => !(k in newProps))
        setConfirm({ ...d, removed })
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const save = async () => {
    if (!confirm) return
    setBusy(true)
    setError("")
    try {
      await guard(() => api.updateAccount(a.id, confirm.patch))
      toast.success("已保存")
      setConfirm(null)
      onSaved(confirm.patch.id)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  if (confirm) {
    const rest = confirm.changes.filter((c) => c.field !== "options" || !optionChanges.length)
    return (
      <div className="flex flex-col gap-4">
        <p className="text-sm">将修改 {rest.length + optionChanges.length} 项</p>
        {rest.length ? <TableFrame>
          <Table className="table-fixed text-xs" aria-label="修改">
            <TableHeader className="bg-muted/50">
              <TableRow><TableHead className="w-24">项目</TableHead><TableHead>原值</TableHead><TableHead>新值</TableHead></TableRow>
            </TableHeader>
            <TableBody>
              {rest.map((c) => (
                <TableRow key={c.field}>
                  <TableCell className="whitespace-normal">{c.label}</TableCell>
                  <TableCell className="font-mono break-all whitespace-normal text-muted-foreground line-through">{c.before}</TableCell>
                  <TableCell className="font-mono break-all whitespace-normal">{c.after}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </TableFrame> : null}
        {optionChanges.length ? <ChangeList changes={optionChanges} /> : null}
        {confirm.removed.length ? <p className="text-sm text-amber-700 dark:text-amber-400" data-removed-options={confirm.removed.join(",")}>新格式不支持、将移除的设置：{confirm.removed.join("、")}</p> : null}
        {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
        <div className="flex gap-2">
          <Button variant="outline" onClick={() => setConfirm(null)}>返回</Button>
          <Button disabled={busy} onClick={() => void save()}>{busy ? <Spinner data-icon="inline-start" /> : null}确认</Button>
        </div>
      </div>
    )
  }
  return (
    <div className="flex flex-col gap-4">
      <dl className="grid grid-cols-[6rem_1fr] items-center gap-x-3 gap-y-2 text-sm">
        <dt className="text-muted-foreground">平台</dt>
        <dd className="flex flex-wrap items-center gap-2"><PlatformTag platform={a.platform} /><PlatformSettingsLink platform={a.platform} onLeave={onLeave} /></dd>
        <dt className="text-muted-foreground">产品预设</dt><dd className="flex flex-wrap items-center gap-2"><PresetTag platform={a.platform} preset={a.preset} />{a.format ? <span className="text-xs text-muted-foreground">{formatLabel(a.format)}</span> : null}</dd>
        <dt className="text-muted-foreground">认证方式</dt><dd><AuthTag auth={a.auth} /></dd>
        <dt className="text-muted-foreground">计费方式</dt><dd><BillingTag billing={a.billing} /></dd>
      </dl>
      {a.credentials.filter((c) => c.can_remove || (!c.required && c.can_authorize)).map((c) => (
        <CredentialAuthorizeSection key={c.slot} account={a} slot={c} onSaved={() => onSaved()} />
      ))}
      <AccountForm mode="edit" type={type} detail={detail} converter={converter} draft={draft} onDraft={(d) => { setDraft(d); setProblems([]) }}
        problems={problems} />
      {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
      <div className="flex gap-2">
        <Button disabled={busy} onClick={() => void review()}>{busy ? <Spinner data-icon="inline-start" /> : null}保存</Button>
        <Button variant="ghost" onClick={() => { setDraft(draftOf(a)); setProblems([]) }}>重置</Button>
      </div>
    </div>
  )
}

/** “模型”标签：这个号上次拉到的清单（只读）。“重新拉清单”只拉这个号（POST /accounts/{id}/sync）。 */
function ModelsTab({ account: a }: { account: Account }) {
  const guard = useGuard()
  const load = React.useCallback(() => api.accountModels(a.id), [a.id])
  const { data, error, loading, reload } = useLoad(load)
  const [q, setQ] = React.useState("")
  const [busy, setBusy] = React.useState(false)
  const sync = async () => {
    setBusy(true)
    try {
      const r = await guard(() => api.syncAccount(a.id))
      if (r.error) toast.error(`同步模型失败：${r.error}`)
      else toast.success(`已同步 ${r.models.length} 个模型`)
      reload()
    } catch (err) {
      toast.error(`同步模型失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setBusy(false)
    }
  }
  const models = data?.models.filter((m) => !q || m.slug.includes(q)) ?? []
  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-2">
        <Input placeholder="搜索模型" value={q} onChange={(e) => setQ(e.target.value)} className="h-8" />
        <Button variant="outline" size="sm" disabled={busy} onClick={() => void sync()}>
          {busy ? <Spinner data-icon="inline-start" /> : <RefreshCwIcon data-icon="inline-start" />}同步模型
        </Button>
      </div>
      {error ? <LoadError message={error} onRetry={reload} /> : null}
      {data?.error ? <p className="text-xs break-words text-destructive">上次同步失败：{data.error}</p> : null}
      {loading && !data ? <Skeleton className="h-40" /> : (
        <TableFrame>
          <Table className="table-fixed text-xs">
            <TableHeader className="bg-muted/50">
              <TableRow><TableHead>模型</TableHead></TableRow>
            </TableHeader>
            <TableBody>
              {models.map((m) => (
                <TableRow key={m.slug}>
                  <TableCell className="truncate font-mono">
                    {m.slug}
                    {m.visibility === "hide" ? (
                      <Badge variant="outline" className="ml-2 h-5 px-1.5 align-middle text-[11px] font-normal text-muted-foreground"
                        title="上游标记为隐藏：不在默认模型清单里显示，仍可调用">隐藏</Badge>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
              {models.length === 0 ? (
                <TableRow><TableCell className="h-16 text-center text-sm text-muted-foreground">{data?.models.length ? "没有匹配的模型" : "暂无模型"}</TableCell></TableRow>
              ) : null}
            </TableBody>
          </Table>
        </TableFrame>
      )}
      <p className="text-xs text-muted-foreground">{data?.fetched_at ? `${formatTime(data.fetched_at)} 同步` : "未同步"}</p>
    </div>
  )
}

/** “凭据”标签：状态、令牌到期、邮箱；重新登录。不显示令牌。 */
function CredentialTab({ account: a, onRelogin }: { account: Account; onRelogin: () => void }) {
  const rows: [string, React.ReactNode][] = [
    ["平台", <PlatformTag key="platform" platform={a.platform} />],
    ["预设", a.preset ? <PresetTag key="preset" platform={a.platform} preset={a.preset} /> : "—"],
    ["认证方式", <AuthTag key="auth" auth={a.auth} />],
    ["计费方式", <BillingTag key="billing" billing={a.billing} />],
    ["状态", credentialText(a.credential_state)],
    ["过期时间", a.expires_at ? formatShort(a.expires_at) : "永不过期"],
    inferenceKind(a) === "apikey" ? ["密钥", a.key_hint || "—"] : ["邮箱", a.email || "—"],
    ["创建时间", formatTime(a.created_at)],
  ]
  return (
    <div className="flex flex-col gap-4">
      <dl className="grid grid-cols-[6rem_1fr] gap-x-3 gap-y-2 text-sm">
        {rows.map(([k, v]) => <React.Fragment key={k}><dt className="text-muted-foreground">{k}</dt><dd>{v}</dd></React.Fragment>)}
      </dl>
      <div className="flex flex-col gap-2">
        <div className="text-sm font-medium">凭据槽位</div>
        {a.credentials.map((c) => (
          <div key={c.slot} className="flex flex-wrap items-center justify-between gap-2 rounded-md border px-3 py-2 text-sm">
            <div>
              <div className="font-medium">{c.title}</div>
              <div className="text-xs text-muted-foreground">
                {c.kind === "oauth" ? "OAuth" : "API Key"} · {c.ready ? "可用" : (c.missing || (c.configured ? "不可用" : "未配置"))}
                {c.purpose ? ` · ${c.purpose}` : ""}
              </div>
            </div>
            {c.expires_at ? <span className="text-xs text-muted-foreground">{formatShort(c.expires_at)} 过期</span> : null}
          </div>
        ))}
      </div>
      {inferenceIsOAuth(a) ? <Button variant="outline" className="self-start" onClick={onRelogin}><LogInIcon data-icon="inline-start" />重新授权</Button> : null}
    </div>
  )
}

/** 一个号的设置弹窗：设置（同加号的表单）、模型、凭据三个标签。 */
export function SettingsDialog({ account, tab, onTab, onOpenChange, onSaved, onRelogin }: {
  account: Account | null
  tab: SettingsTab
  onTab: (t: SettingsTab) => void
  onOpenChange: (open: boolean) => void
  onSaved: (newID?: string) => void
  onRelogin: (a: Account) => void
}) {
  return (
    <Dialog open={account !== null} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(90svh,56rem)] flex-col gap-0 p-0 sm:max-w-3xl">
        {account ? (
          <>
            <DialogHeader className="border-b p-4">
              <DialogTitle className="flex items-center gap-2">
                {account.id}<PlatformTag platform={account.platform} /><PresetTag platform={account.platform} preset={account.preset} /><AuthTag auth={account.auth} /><BillingTag billing={account.billing} />
              </DialogTitle>
              <DialogDescription>{[account.note, account.email || account.key_hint].filter(Boolean).join(" · ") || "—"}</DialogDescription>
            </DialogHeader>
            <Tabs value={tab} onValueChange={(v) => onTab(v as SettingsTab)} className="min-h-0 flex-1 gap-0">
              <div className="px-4 pt-3"><TabsList>
                <TabsTrigger value="basic">基本设置</TabsTrigger>
                <TabsTrigger value="models">模型</TabsTrigger>
                <TabsTrigger value="credential">凭证</TabsTrigger>
              </TabsList></div>
              <div className="min-h-0 flex-1 overflow-y-auto p-4">
                <TabsContent value="basic"><SettingsTab key={`${account.id}-${account.options}-${account.proxy}-${account.disable_cooling}-${account.preset}-${account.billing}`} account={account} onSaved={onSaved} onLeave={() => onOpenChange(false)} /></TabsContent>
                <TabsContent value="models"><ModelsTab account={account} /></TabsContent>
                <TabsContent value="credential"><CredentialTab account={account} onRelogin={() => onRelogin(account)} /></TabsContent>
              </div>
            </Tabs>
          </>
        ) : null}
      </DialogContent>
    </Dialog>
  )
}
