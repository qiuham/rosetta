import * as React from "react"
import { CheckCircle2Icon, CopyIcon, ExternalLinkIcon, FileJsonIcon, KeyRoundIcon, LogInIcon, XCircleIcon } from "lucide-react"
import { toast } from "sonner"

import { AccountForm } from "@/components/accounts/account-form"
import { ImportStep } from "@/components/accounts/import-step"
import { converterOf, draftProblems, emptyDraft, settingsOf, type AccountDraft } from "@/components/accounts/draft"
import { canProbe } from "@/components/accounts/model"
import { checkModelKey, MapTable } from "@/components/options-form"
import { AuthTag, PlatformIcon } from "@/components/plugin-tag"
import { PluginID } from "@/components/plugins/plugin-id"
import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Item } from "@/components/ui/item"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { Textarea } from "@/components/ui/textarea"
import { api, type AuthKind, type OAuthStarted, type PlatformDoc, type Plugin, type Problem } from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { windowName } from "@/lib/format"
import { cn } from "@/lib/utils"
import { allPlatforms, platformDoc, usePlugins } from "@/lib/vendor"

/** 加号的方式：网页登录、导入凭据 JSON、填 API key。 */
type Method = "login" | "import" | "apikey"

const methods: Record<Method, { auth: AuthKind; title: string; note: string; icon: React.ReactNode }> = {
  login: { auth: "oauth", title: "浏览器授权", note: "登录后粘贴回调 URL", icon: <LogInIcon /> },
  import: { auth: "oauth", title: "导入", note: "凭证文件、CPA、sub2api", icon: <FileJsonIcon /> },
  apikey: { auth: "apikey", title: "API Key", note: "", icon: <KeyRoundIcon /> },
}

/** 加完的一个号：新号还是更新了哪个已有的号。 */
type Done = { account: string; email: string; plan: string; updated: boolean }

/** 加完以后自动做的事的进度：拉模型清单、探测额度。 */
type Task = { state: "running" | "ok" | "failed" | "skipped"; text: string }

/**
 * 步骤（用户 11-27 定）：选平台（平台目录里的全部平台，一个平台一张卡片；没有插件适用的灰色、标“暂无插件”、点不了）→
 * 选插件（这个平台有几个插件适用时才有）→ 选认证方式 → 基本信息和设置 → 登录 / API key / 导入 → 结果。号记下平台和插件。
 */
type Step = "platform" | "plugin" | "method" | "basic" | "cred" | "done"

const stepNames: Record<Step, string> = { platform: "选择平台", plugin: "选择插件", method: "添加方式", basic: "基本信息", cred: "凭证", done: "完成" }

/** 适用平台 name 的插件，按插件的先后。 */
const pluginsFor = (plugins: Plugin[], name: string) => plugins.filter((p) => p.platforms.some((x) => x.name === name))

/** 卡片上的认证方式：适用的插件收的认证方式的并集。 */
function authsOf(ps: Plugin[]): AuthKind[] {
  const set = new Set(ps.flatMap((p) => p.auths))
  return (["oauth", "apikey"] as AuthKind[]).filter((a) => set.has(a))
}

/**
 * 添加账号对话框（设计稿第一节）：见 Step。卡片的文字、平台的图标来自平台目录和插件元数据（GET /plugins），网页不写死。
 * relogin 给了时是重新授权这个号：跳过前面几步，直接到登录（换令牌走号的代理）。
 * 每次打开前父组件换一个 key，从第 1 步开始。
 */
export function AddDialog({ open, onOpenChange, plugins, relogin, onChanged, onView }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  plugins: Plugin[]
  relogin?: { id: string; plugin: string }
  /** 加了、改了号：账号页重新读。 */
  onChanged: () => void
  /** “查看这个号”。 */
  onView: (id: string) => void
}) {
  usePlugins()
  const guard = useGuard()
  const { data: convs } = useLoad(api.converters)
  const [step, setStep] = React.useState<Step>(relogin ? "cred" : "platform")
  const [platform, setPlatform] = React.useState("")
  const [pluginID, setPluginID] = React.useState(relogin?.plugin ?? "")
  const [method, setMethod] = React.useState<Method>("login")
  const plugin = plugins.find((p) => p.id === pluginID)
  const [draft, setDraft] = React.useState<AccountDraft>(() => emptyDraft(plugin))
  const [done, setDone] = React.useState<Done[]>([])
  const auth = methods[method].auth
  const converter = converterOf(convs?.converters ?? [], plugin, auth, draft.format)
  const catalog = allPlatforms()
  const candidates = platform ? pluginsFor(plugins, platform) : []

  const takePlugin = (p: Plugin, pf: string) => {
    setPluginID(p.id)
    setDraft(emptyDraft(p, pf))
    setStep("method")
  }
  const choosePlatform = (pf: PlatformDoc) => {
    const ps = pluginsFor(plugins, pf.name)
    if (ps.length === 0) return
    setPlatform(pf.name)
    if (ps.length === 1) takePlugin(ps[0], pf.name)
    else setStep("plugin")
  }
  const chooseMethod = (m: Method) => {
    setMethod(m)
    setStep(m === "import" ? "cred" : "basic") // 导入的号用文件里带的设置，不填基本信息
  }
  const finish = (d: Done[]) => {
    setDone(d)
    setStep("done")
    onChanged()
  }
  const again = () => {
    setStep("platform")
    setPlatform("")
    setPluginID("")
    setDone([])
  }
  /** 方式这一步的“上一步”：有选插件就回选插件，否则回第 1 步。 */
  const backFromMethod = () => setStep(candidates.length > 1 ? "plugin" : "platform")
  // 显示的步骤：重新授权只有后两步；只有一个插件适用时没有“选择插件”；导入没有“基本信息”。
  const steps = (Object.keys(stepNames) as Step[]).filter((s) => relogin ? s === "cred" || s === "done"
    : !(s === "plugin" && candidates.length < 2) && !(s === "basic" && method === "import"))
  const methodsOf = (p: Plugin | undefined): Method[] => !p ? [] : [
    ...(p.auths.includes("oauth") ? (["login", "import"] as Method[]) : []),
    ...(p.auths.includes("apikey") ? (["apikey"] as Method[]) : []),
  ]

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className={cn("flex max-h-[min(92svh,56rem)] flex-col gap-0 p-0", step === "cred" && method === "import" ? "sm:max-w-4xl" : "sm:max-w-2xl")}>
        <DialogHeader className="border-b p-4">
          <DialogTitle>{relogin ? `重新授权 ${relogin.id}` : "添加账号"}</DialogTitle>
          <DialogDescription>
            <span className="flex flex-wrap gap-x-3 gap-y-1">
              {steps.map((s, i) => (
                <span key={s} className={cn("text-xs", s === step ? "font-medium text-foreground" : "text-muted-foreground")}>
                  {i + 1}. {stepNames[s]}
                </span>
              ))}
            </span>
          </DialogDescription>
        </DialogHeader>
        <div className="min-h-0 flex-1 overflow-y-auto p-4">
          {step === "platform" ? (
            <div className="grid gap-3 sm:grid-cols-2" role="list" aria-label="平台">
              {catalog.length === 0 ? <p className="text-sm text-muted-foreground">暂无平台</p> : null}
              {catalog.map((pf) => {
                const ps = pluginsFor(plugins, pf.name)
                const none = ps.length === 0
                return (
                  <Item key={pf.name} variant="outline" render={<button type="button" disabled={none} />} role="listitem" onClick={() => choosePlatform(pf)}
                    data-card={pf.name} data-disabled={none || undefined} aria-disabled={none}
                    className={cn("grid gap-1.5 p-4 text-left", none ? "cursor-not-allowed opacity-50" : "hover:border-primary hover:bg-muted/50")}>
                    <span className="flex items-center gap-2 font-medium">
                      <PlatformIcon platform={pf} className={cn("size-5", none && "grayscale")} />
                      {pf.title}
                    </span>
                    {none ? <span className="text-sm text-muted-foreground">暂无插件</span>
                      : ps.length === 1 && ps[0].note ? <span className="text-sm text-muted-foreground">{ps[0].note}</span> : null}
                    {none ? null : <span className="flex gap-1.5">{authsOf(ps).map((a) => <AuthTag key={a} auth={a} />)}</span>}
                  </Item>
                )
              })}
            </div>
          ) : null}

          {step === "plugin" ? (
            <div className="grid gap-3">
              <p className="text-sm text-muted-foreground">平台：{platformDoc(platform)?.title ?? platform}</p>
              <div className="grid gap-3 sm:grid-cols-2" role="list" aria-label="插件">
                {candidates.map((p) => (
                  <Item key={p.id} variant="outline" render={<button type="button" />} role="listitem" onClick={() => takePlugin(p, platform)}
                    data-plugin-card={p.id} className="grid gap-1.5 p-4 text-left hover:border-primary hover:bg-muted/50">
                    <span className="font-medium">{p.name}</span>
                    {p.note ? <span className="text-sm text-muted-foreground">{p.note}</span> : null}
                    <PluginID id={p.id} copy={false} />
                    <span className="flex gap-1.5">{p.auths.map((a) => <AuthTag key={a} auth={a} />)}</span>
                  </Item>
                ))}
              </div>
              <DialogFooter><Button variant="outline" onClick={() => setStep("platform")}>上一步</Button></DialogFooter>
            </div>
          ) : null}

          {step === "method" && plugin ? (
            <div className="grid gap-3">
              <p className="text-sm text-muted-foreground">{headLine(plugin, draft.platform, candidates.length > 1)}</p>
              {methodsOf(plugin).map((m) => (
                <Item key={m} variant="outline" render={<button type="button" />} onClick={() => chooseMethod(m)}
                  className="flex-nowrap items-start gap-3 p-4 text-left hover:border-primary hover:bg-muted/50 [&_svg]:mt-0.5 [&_svg]:size-4">
                  {methods[m].icon}
                  <span className="grid gap-1"><span className="font-medium">{methods[m].title}</span><span className="text-sm text-muted-foreground">{methods[m].note}</span></span>
                </Item>
              ))}
              <DialogFooter><Button variant="outline" onClick={backFromMethod}>上一步</Button></DialogFooter>
            </div>
          ) : null}

          {step === "basic" && plugin ? (
            <BasicStep plugin={plugin} several={candidates.length > 1} method={method} converter={converter} draft={draft} setDraft={setDraft}
              onBack={() => setStep("method")} onNext={() => setStep("cred")} />
          ) : null}

          {step === "cred" && method === "login" && (plugin || relogin) ? (
            <LoginStep plugin={plugin} relogin={relogin} draft={draft} onBack={relogin ? undefined : () => setStep("basic")}
              onDone={(r) => finish([r])} guard={guard} />
          ) : null}
          {step === "cred" && method === "apikey" && plugin ? (
            <ApiKeyStep plugin={plugin} draft={draft} onBack={() => setStep("basic")} onDone={(r) => finish([r])} guard={guard} />
          ) : null}
          {step === "cred" && method === "import" && plugin ? (
            <ImportStep plugin={plugin} onBack={() => setStep("method")} onChanged={onChanged} onDone={finish} guard={guard} />
          ) : null}

          {step === "done" ? (
            <ResultStep plugin={pluginID} done={done} relogin={!!relogin} draftMap={(draft.options.model_map ?? {}) as Record<string, string>}
              draftOptions={draft.options} onChanged={onChanged}
              onView={(id) => { onOpenChange(false); onView(id) }} onAgain={relogin ? undefined : again} />
          ) : null}
        </div>
      </DialogContent>
    </Dialog>
  )
}

/** 第 3 步：基本信息和“高级”。名字先本地查写法；名字重名、代理、设置等点“下一步”时再问后端（不在每次输入时调接口）。
 * 有问题时不能下一步。映射表先填插件给的推荐起点表（有的话）。 */
function BasicStep({ plugin, several, method, converter, draft, setDraft, onBack, onNext }: {
  plugin: Plugin
  /** 这个平台有几个插件适用（选过插件）：这一行带上插件名称。 */
  several: boolean
  method: Method
  converter: ReturnType<typeof converterOf>
  draft: AccountDraft
  setDraft: React.Dispatch<React.SetStateAction<AccountDraft>>
  onBack: () => void
  onNext: () => void
}) {
  const auth = methods[method].auth
  const guard = useGuard()
  const [problems, setProblems] = React.useState<Problem[]>([])
  const [checking, setChecking] = React.useState(false)
  const gen = React.useRef(0) // 表单改一次加一；旧的“下一步”检查回来时发现代次变了就丢掉
  React.useEffect(() => () => { gen.current++ }, []) // 离开这一步（点“上一步”、关窗）也不让旧响应再前进
  const local = draftProblems(draft, plugin, converter)
  const shown: Problem[] = [...local, ...problems.filter((p) => !local.some((x) => x.field === p.field))]
  const onFormDraft = (d: AccountDraft) => {
    gen.current++
    setProblems([]) // 改了任何一项，上次点“下一步”查出来的问题先清掉；再点时重查
    setChecking(false)
    setDraft(d)
  }
  const seeded = React.useRef(false)
  React.useEffect(() => {
    if (seeded.current || draft.options.model_map) return
    seeded.current = true
    api.suggestedMap(plugin.id).then((s) => {
      if (s.source === "none" || Object.keys(s.map).length === 0) return
      setDraft((prev) => prev.options.model_map ? prev : ({ ...prev, options: { ...prev.options, model_map: s.map } }))
    }).catch(() => undefined)
  }, [plugin.id, draft.options.model_map, setDraft])
  const next = async () => {
    if (checking) return
    const localProblems = draftProblems(draft, plugin, converter)
    if (localProblems.length > 0) {
      setProblems(localProblems)
      return
    }
    const g = gen.current
    setChecking(true)
    try {
      const r = await guard(() => api.checkAccount({ id: draft.id.trim(), plugin: plugin.id, auth, ...settingsOf(draft) }))
      if (g !== gen.current) return
      setProblems(r.problems)
      if (r.problems.length === 0) onNext()
    } catch (err) {
      if (g === gen.current) setProblems([{ field: "", message: err instanceof Error ? err.message : String(err) }])
    } finally {
      if (g === gen.current) setChecking(false)
    }
  }
  return (
    <div className="grid gap-4">
      <p className="text-sm text-muted-foreground">{headLine(plugin, draft.platform, several)} · {methods[method].title}</p>
      <AccountForm mode="new" plugin={plugin} converter={converter} draft={draft} onDraft={onFormDraft} problems={shown} />
      <DialogFooter>
        <Button variant="outline" onClick={onBack}>上一步</Button>
        <Button disabled={checking} onClick={() => void next()}>{checking ? <Spinner data-icon="inline-start" /> : null}下一步</Button>
      </DialogFooter>
    </div>
  )
}

/** “平台：DeepSeek”这一行：选的平台的名字；选过插件时加上“ · 插件：名称”。 */
function headLine(plugin: Plugin, platform: string, several: boolean) {
  const title = platformDoc(platform)?.title ?? plugin.platforms.find((p) => p.name === platform)?.title ?? platform
  return several ? `平台：${title} · 插件：${plugin.name}` : `平台：${title}`
}

type Guard = ReturnType<typeof useGuard>

const errText = (err: unknown) => (err instanceof Error ? err.message : String(err))

/** 回调地址里的 state（贴的是不是这次登录的，先在网页上看一眼）；整段地址、查询串、Claude 的 code#state 都认。
 * query 为真表示贴的是一段地址或查询串，原样交给服务端解析；只有 code 时才需要网页补上这次登录的 state。 */
function callbackInput(text: string): { state: string | null; query: boolean; problem?: string } {
  const t = text.trim()
  if (!t) return { state: null, query: false, problem: "请粘贴回调 URL" }
  if (t.length > 4096) return { state: null, query: false, problem: "回调 URL 太长（最多 4 KB）" }
  const isURL = /^[a-z][a-z0-9+.-]*:/i.test(t) || t.startsWith("/") || t.includes("?")
  if (isURL || t.includes("=")) {
    let u: URL
    try {
      u = isURL ? new URL(t, "http://local") : new URL("http://local/?" + t.replace(/^\?/, ""))
    } catch {
      return { state: null, query: true, problem: "回调 URL 格式错误" }
    }
    const err = u.searchParams.get("error") ?? ""
    const code = u.searchParams.get("code") ?? ""
    let state = u.searchParams.get("state")
    if (!state && code && u.hash) {
      const frag = u.hash.slice(1)
      if (frag && !frag.includes("=")) state = frag
    }
    if (err || u.searchParams.get("error_description")) return { state, query: true }
    if (!code) return { state, query: true, problem: "回调 URL 缺少 code 或 error" }
    if (!state) return { state, query: true, problem: "回调 URL 缺少 state" }
    return { state, query: true }
  }
  if (/\s/.test(t)) return { state: null, query: false, problem: "回调内容不能包含空白字符" }
  const i = t.indexOf("#")
  if (i >= 0) {
    const code = t.slice(0, i)
    const state = t.slice(i + 1)
    if (!code || !state) return { state: state || null, query: false, problem: "回调内容缺少 code 或 state" }
    return { state, query: false }
  }
  return { state: null, query: false }
}

/**
 * 第 4 步：登录（照 CPA 的引导，只留手贴）。进来就生成登录地址；主按钮“打开登录页”，旁边“复制链接”；
 * 整段地址、只有查询串、只有 code 都认；底部状态行写等多久过期、换令牌中、失败原因和“重新开始”。
 */
function LoginStep({ plugin, relogin, draft, onBack, onDone, guard }: {
  plugin: Plugin | undefined
  relogin?: { id: string; plugin: string }
  draft: AccountDraft
  onBack?: () => void
  onDone: (r: Done) => void
  guard: Guard
}) {
  const [started, setStarted] = React.useState<OAuthStarted | null>(null)
  const [callback, setCallback] = React.useState("")
  const [status, setStatus] = React.useState<{ kind: "starting" | "waiting" | "redeeming" | "failed"; text?: string }>({ kind: "starting" })
  const [now, setNow] = React.useState(() => Date.now())
  React.useEffect(() => {
    const t = setInterval(() => setNow(Date.now()), 15_000)
    return () => clearInterval(t)
  }, [])
  const start = React.useCallback(async () => {
    setStatus({ kind: "starting" })
    setCallback("")
    setStarted(null)
    try {
      const body = relogin ? { account: relogin.id } : { plugin: plugin!.id, account: draft.id.trim(), ...settingsOf(draft) }
      setStarted(await guard(() => api.oauthStart(body)))
      setNow(Date.now())
      setStatus({ kind: "waiting" })
    } catch (err) {
      setStatus({ kind: "failed", text: errText(err) })
    }
  }, [relogin, plugin, draft, guard])
  const once = React.useRef(false)
  React.useEffect(() => {
    if (once.current) return
    once.current = true
    void start()
  }, [start])
  const parsed = callbackInput(callback)
  const callbackMismatch = !!parsed.state && !!started && parsed.state !== started.state
  const callbackIssue = callback.trim() ? parsed.problem ?? (callbackMismatch ? "回调 URL 与本次登录不符" : "") : ""
  const submit = async () => {
    const text = callback.trim()
    if (parsed.problem || callbackMismatch) {
      setStatus({ kind: "failed", text: parsed.problem ?? "回调 URL 与本次登录不符" })
      return
    }
    setStatus({ kind: "redeeming" })
    try {
      // 只有裸 code 时才补本次登录的 state；查询串、整段地址（包括带 error 的）原样交给服务端解析。
      const cb = parsed.query || parsed.state ? text : `code=${encodeURIComponent(text)}&state=${started!.state}`
      const r = await guard(() => api.oauthFinish({ callback: cb }))
      const id = relogin?.id ?? draft.id.trim()
      onDone({ account: r.account, email: r.email, plan: r.plan, updated: !!relogin || r.account !== id })
    } catch (err) {
      setStatus({ kind: "failed", text: errText(err) })
    }
  }
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(started!.url)
      toast.success("已复制")
    } catch {
      toast.error("复制失败")
    }
  }
  const left = started?.expires_at ? Math.max(0, Math.ceil((Date.parse(started.expires_at) - now) / 60_000)) : 0
  return (
    <div className="grid gap-4 text-sm">
      <ol className="grid gap-4">
        <li className="grid gap-2">
          <span><b>1.</b> 打开授权页并完成登录</span>
          <div className="flex flex-wrap gap-2">
            <Button size="sm" disabled={!started} nativeButton={false} render={<a href={started?.url} target="_blank" rel="noreferrer" />}>
              <ExternalLinkIcon data-icon="inline-start" />打开链接
            </Button>
            <Button size="sm" variant="outline" disabled={!started} onClick={() => void copy()}><CopyIcon data-icon="inline-start" />复制链接</Button>
          </div>
        </li>
        <li className="grid gap-2">
          <FieldLabel htmlFor="cb"><span><b>2.</b> 粘贴回调 URL</span></FieldLabel>
          <Textarea id="cb" className="h-20 font-mono text-xs" placeholder="http://localhost:…/callback?code=…&state=…"
            value={callback} onChange={(e) => setCallback(e.target.value)} />
          {callbackIssue ? <p className="text-xs text-destructive">{callbackIssue}</p> : null}
          {import.meta.env.MODE === "mock" && started ? (
            <Button type="button" variant="ghost" size="xs" className="justify-self-start"
              onClick={() => setCallback(`http://localhost:1455/auth/callback?code=mock&state=${started.state}`)}>模拟填入</Button>
          ) : null}
        </li>
      </ol>
      <Item variant="outline" size="xs" role="status" className={cn("text-xs", status.kind === "failed" ? "border-destructive/40 text-destructive" : "text-muted-foreground")}>
        {status.kind === "starting" ? <><Spinner />正在生成授权链接…</> : null}
        {status.kind === "waiting" ? <>等待授权 · {left} 分钟后过期</> : null}
        {status.kind === "redeeming" ? <><Spinner />授权中…</> : null}
        {status.kind === "failed" ? <>授权失败：{status.text}<Button size="xs" variant="outline" onClick={() => void start()}>重新开始</Button></> : null}
      </Item>
      <DialogFooter>
        {onBack ? <Button variant="outline" onClick={onBack}>上一步</Button> : null}
        <Button disabled={!started || !callback.trim() || !!callbackIssue || status.kind === "redeeming"} onClick={() => void submit()}>完成授权</Button>
      </DialogFooter>
    </div>
  )
}

/** 第 4 步：填 API key。 */
function ApiKeyStep({ plugin, draft, onBack, onDone, guard }: { plugin: Plugin; draft: AccountDraft; onBack: () => void; onDone: (r: Done) => void; guard: Guard }) {
  const [key, setKey] = React.useState("")
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const submit = async () => {
    setBusy(true)
    setError("")
    try {
      const id = draft.id.trim()
      await guard(() => api.addAccount({ id, plugin: plugin.id, credentials: JSON.stringify({ api_key: key.trim() }), ...settingsOf(draft) }))
      onDone({ account: id, email: "", plan: "", updated: false })
    } catch (err) {
      setError(errText(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="grid gap-4">
      <Field>
        <FieldLabel htmlFor="ak">API key</FieldLabel>
        <Input id="ak" type="password" autoComplete="off" spellCheck={false} className="font-mono" placeholder="sk-…" value={key} onChange={(e) => setKey(e.target.value)} />
        <p className="text-xs text-muted-foreground">保存后不再显示</p>
      </Field>
      {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
      <DialogFooter>
        <Button variant="outline" onClick={onBack}>上一步</Button>
        <Button disabled={busy || !key.trim()} onClick={() => void submit()}>{busy ? <Spinner data-icon="inline-start" /> : null}添加</Button>
      </DialogFooter>
    </div>
  )
}

/**
 * 第 5 步：结果。每个号：名字、邮箱、套餐、新号还是更新了哪个已有的号；自动拉模型清单、探测额度（能探测的号），显示进度。
 * 只加了一个新号时，按它拉到的清单给一份推荐映射（GET /suggested-map），能改能删，点“存成这个号的映射”才写进号的设置。
 */
function ResultStep({ plugin, done, relogin, draftMap, draftOptions, onChanged, onView, onAgain }: {
  plugin: string
  done: Done[]
  relogin: boolean
  draftMap: Record<string, string>
  draftOptions: Record<string, unknown>
  onChanged: () => void
  onView: (id: string) => void
  onAgain?: () => void
}) {
  const guard = useGuard()
  const [tasks, setTasks] = React.useState<Record<string, { models: Task; probe: Task }>>({})
  const [suggest, setSuggest] = React.useState<Record<string, string> | null>(null)
  const [saved, setSaved] = React.useState(false)
  const single = done.length === 1 && !done[0].updated && !relogin ? done[0].account : ""
  React.useEffect(() => {
    let live = true
    const set = (id: string, k: "models" | "probe", t: Task) => { if (live) setTasks((s) => ({ ...s, [id]: { ...(s[id] ?? { models: t, probe: t }), [k]: t } })) }
    for (const d of done) {
      set(d.account, "models", { state: "running", text: "正在同步模型" })
      set(d.account, "probe", { state: "running", text: "正在查询额度" })
      void api.syncAccount(d.account).then((m) => {
        set(d.account, "models", m.error ? { state: "failed", text: `同步模型失败：${m.error}` } : { state: "ok", text: `${m.models.length} 个模型` })
        if (live) onChanged() // 账号页的卡片跟着显示清单
        if (d.account === single && !m.error) {
          return api.suggestedMap(plugin, d.account).then((s) => {
            if (live && s.source === "models" && Object.keys(s.map).length) setSuggest(s.map)
          })
        }
      }).catch((err: unknown) => set(d.account, "models", { state: "failed", text: `同步模型失败：${errText(err)}` }))
      void api.accounts().then((l) => {
        const a = l.accounts.find((x) => x.id === d.account)
        if (!a || !canProbe(a)) {
          set(d.account, "probe", { state: "skipped", text: "不支持查询额度" })
          return
        }
        return api.probeAccount(d.account).then((r) => {
          const usage = r.usage.map((u) => `${windowName(u.minutes)} 已用 ${Math.round(u.used_percent)}%`).join("，")
          set(d.account, "probe", r.error ? { state: "failed", text: `查询额度失败：${r.error}` } : { state: "ok", text: usage || "暂无额度数据" })
        })
      }).catch((err: unknown) => set(d.account, "probe", { state: "failed", text: `查询额度失败：${errText(err)}` }))
    }
    return () => { live = false }
  }, [done, plugin, single, onChanged])
  const saveMap = async () => {
    try {
      await guard(() => api.updateAccount(single, { options: JSON.stringify({ ...draftOptions, model_map: suggest }) }))
      setSaved(true)
      toast.success("映射已保存")
      onChanged()
    } catch (err) {
      toast.error(errText(err))
    }
  }
  return (
    <div className="grid gap-4">
      {done.map((d) => (
        <Item key={d.account} variant="outline" className="grid gap-1.5 p-3">
          <div className="flex items-center gap-2"><CheckCircle2Icon className="size-4 text-success" />
            <span className="font-semibold">{d.account}</span>
            <span className="text-muted-foreground">{relogin ? "已重新授权" : d.updated ? "已更新" : "已添加"}</span>
          </div>
          {d.email || d.plan ? <p className="text-xs text-muted-foreground">{[d.email, d.plan && `套餐 ${d.plan}`].filter(Boolean).join(" · ")}</p> : null}
          {(["models", "probe"] as const).map((k) => {
            const t = tasks[d.account]?.[k]
            if (!t) return null
            return (
              <p key={k} className={cn("flex items-center gap-1.5 text-xs", t.state === "failed" ? "text-destructive" : "text-muted-foreground")}>
                {t.state === "running" ? <Spinner className="size-3" /> : t.state === "failed" ? <XCircleIcon className="size-3" /> : null}{t.text}
              </p>
            )
          })}
        </Item>
      ))}
      {single && suggest ? (
        <Item variant="outline" className="grid gap-2 p-3">
          <p className="text-sm font-medium">推荐映射</p>
          {Object.keys(draftMap).length ? <p className="text-xs text-muted-foreground">保存会覆盖已填映射</p> : null}
          <MapTable label="推荐映射" value={suggest} onChange={setSuggest} from="请求模型" to="实际模型" check={checkModelKey} disabled={saved} />
          <Button size="sm" className="justify-self-start" disabled={saved} onClick={() => void saveMap()}>{saved ? "已保存" : "保存映射"}</Button>
        </Item>
      ) : null}
      <DialogFooter>
        {onAgain ? <Button variant="outline" onClick={onAgain}>继续添加</Button> : null}
        <Button onClick={() => onView(done[0]?.account ?? "")}>查看账号</Button>
      </DialogFooter>
    </div>
  )
}
