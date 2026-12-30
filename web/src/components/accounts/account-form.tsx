import * as React from "react"
import { ChevronDownIcon } from "lucide-react"

import { billingModesOf, defaultBaseOf } from "@/components/accounts/platform"
import type { AccountDraft, HeaderRow } from "@/components/accounts/draft"
import { Field as OptionField, fillOriginals, inheritedOf, OptionsForm, prune, RowsTable, type JSONSchema, type Layer } from "@/components/options-form"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Field as ShadField, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import type { Converter, Problem, TypeDetail, TypeItem } from "@/api/client"
import { formatLabel, presetNeedsQueryCredential } from "@/lib/vendor"
import { cn } from "@/lib/utils"

/** 表单里的一项：名字、控件、问题（红字）或一句说明。加号对话框选接口格式也用它。 */
export function AccountField({ label, hint, problem, children, htmlFor, required }: {
  label: string
  hint?: React.ReactNode
  problem?: string
  children: React.ReactNode
  htmlFor?: string
  required?: boolean
}) {
  return (
    <ShadField className="gap-1.5" data-invalid={problem ? true : undefined}>
      <FieldLabel htmlFor={htmlFor}>{label}{required ? <span className="text-muted-foreground" title="必填">*</span> : null}</FieldLabel>
      {children}
      {problem ? <FieldError className="text-xs">{problem}</FieldError> : hint ? <FieldDescription className="text-xs">{hint}</FieldDescription> : null}
    </ShadField>
  )
}

/**
 * 号的设置表单（设计稿第一节第 3 步、第二节“设置”）：基本信息，加设置表单（同平台设置页的 OptionsForm：同一套分组和控件，
 * 对话框里目录收成顶上一排分组按钮）。加号和号的“设置”对话框用同一套；加号时设置表单收在“更多设置”里。
 * 上一层是平台设置（含默认值）：空着的项显示上一层的值（灰色），只把改了的写进号的设置。
 * 平台、认证方式建号后不能改（父组件显示），名字不能改；接口格式加号时在“认证方式”那一步选（多格式的平台），改号时在这里改。
 */
export function AccountForm({ mode, type, detail, converter, draft, onDraft, problems }: {
  mode: "new" | "edit"
  /** 号的平台和它的详情（转换器、平台设置）。 */
  type: TypeItem
  detail: TypeDetail
  /** 号用的转换器（按认证方式、格式找，见 converterOf）；找不到时没有设置表单。 */
  converter: Converter | undefined
  draft: AccountDraft
  onDraft: (d: AccountDraft) => void
  problems: Problem[]
}) {
  const [open, setOpen] = React.useState(false)
  const set = <K extends keyof AccountDraft>(k: K, v: AccountDraft[K]) => onDraft({ ...draft, [k]: v })
  const problem = (f: string) => problems.filter((p) => p.field === f).map((p) => p.message).join("；")
  const schema = converter?.schema as JSONSchema | undefined
  // 默认值：第 1 层默认值叠上平台设置，空着的长文字填上官方原文（框里直接放原文，灰色）。
  const inherited: Layer = fillOriginals(inheritedOf(schema, converter?.defaults, detail.settings.value), converter?.originals)
  const edit = mode === "edit"
  const multiFormat = type.formats.length > 1
  const auth = converter?.auth || type.auths[0] || "apikey"
  // 地址留空时用的：平台设置的，否则预设/平台这个格式的默认地址（同后端 resolved）。
  // 格式：几种格式的平台是号选的；一种格式的是转换器的。
  const fmt = multiFormat ? draft.format : converter?.format ?? ""
  const defaultBase = defaultBaseOf(detail, type, fmt, draft.preset)
  const billingModes = billingModesOf(type, auth, draft.preset)
  const allowedPresets = (type.presets ?? []).filter((p) => p.modes.some((m) => m.auth === auth))
  const preset = allowedPresets.find((p) => p.id === draft.preset)
  const queryCred = presetNeedsQueryCredential(type.name, draft.preset)
  const presetField = allowedPresets.length ? (
    <AccountField label="产品预设" htmlFor="af-preset" problem={problem("preset")} hint={preset?.description}>
      <Select value={draft.preset || "__none__"} onValueChange={(v) => {
        const raw = String(v ?? "__none__")
        const id = raw === "__none__" ? "" : raw
        const pr = allowedPresets.find((p) => p.id === id)
        const mode = pr?.modes.find((m) => m.auth === auth) ?? pr?.modes[0]
        const keepQuery = presetNeedsQueryCredential(type.name, id)
        onDraft({
          ...draft, preset: id, billing: mode?.billing ?? (auth === "oauth" ? "subscription" : "metered"),
          ...(keepQuery ? {} : { query_access_key_id: "", query_secret_access_key: "", query_secret_saved: false }),
        })
      }} items={[{ value: "__none__", label: "不使用预设" }, ...allowedPresets.map((p) => ({ value: p.id, label: p.title }))]}>
        <SelectTrigger id="af-preset" className="w-full" aria-label="产品预设"><SelectValue placeholder="请选择产品预设" /></SelectTrigger>
        <SelectContent><SelectItem value="__none__">不使用预设</SelectItem>{allowedPresets.map((p) => <SelectItem key={p.id} value={p.id}>{p.title}</SelectItem>)}</SelectContent>
      </Select>
    </AccountField>
  ) : null
  const billingField = (
    <AccountField label="计费方式" htmlFor="af-billing" problem={problem("billing")}>
      <Select value={draft.billing} onValueChange={(v) => set("billing", String(v ?? "metered") as AccountDraft["billing"])}
        items={billingModes.map((b) => ({ value: b, label: b === "subscription" ? "订阅套餐" : "按量计费" }))}>
        <SelectTrigger id="af-billing" className="w-full" aria-label="计费方式"><SelectValue /></SelectTrigger>
        <SelectContent>{billingModes.map((b) => <SelectItem key={b} value={b}>{b === "subscription" ? "订阅套餐" : "按量计费"}</SelectItem>)}</SelectContent>
      </Select>
    </AccountField>
  )
  const queryCredFields = queryCred ? (
    <>
      <AccountField label="阿里云 AccessKey ID" htmlFor="af-qak" problem={problem("query_access_key_id")} hint="仅用于查询百炼 Token Plan 额度，和推理 Key 分开保存">
        <Input id="af-qak" autoComplete="off" spellCheck={false} placeholder="LTAI…" value={draft.query_access_key_id}
          onChange={(e) => set("query_access_key_id", e.target.value)} />
      </AccountField>
      <AccountField label="阿里云 SecretAccessKey" htmlFor="af-qsk" problem={problem("query_secret_access_key")}
        hint={draft.query_secret_saved ? "已保存，留空不改；填写则替换" : "仅用于查询额度"}>
        <Input id="af-qsk" type="password" autoComplete="off" spellCheck={false} placeholder={draft.query_secret_saved ? "已保存" : "…"} value={draft.query_secret_access_key}
          onChange={(e) => set("query_secret_access_key", e.target.value)} />
      </AccountField>
    </>
  ) : null
  const otherProblems = problems.filter((p) => !["id", "note", "proxy", "base_url", "format", "preset", "billing", "query_access_key_id", "query_secret_access_key", "max_concurrency", "headers", "options"].includes(p.field))
  const headersSchema = schema?.properties?.headers
  const settingProblems = ["options", "headers", "max_concurrency"].map(problem).filter(Boolean)
  const connectionProblems = ["proxy", "base_url", "query_access_key_id", "query_secret_access_key"].map(problem).filter(Boolean)
  const expanded = edit || open || connectionProblems.length > 0
  const proxyField = (
    <AccountField label="代理" htmlFor="af-proxy" problem={problem("proxy")} hint="留空不使用代理">
      <Input id="af-proxy" autoComplete="off" spellCheck={false} placeholder="socks5://127.0.0.1:1080" value={draft.proxy} onChange={(e) => set("proxy", e.target.value)} />
    </AccountField>
  )
  const baseField = (
    <AccountField label="地址" required={!defaultBase} htmlFor="af-base" problem={problem("base_url")} hint={defaultBase ? "留空则使用默认地址" : undefined}>
      <Input id="af-base" autoComplete="off" spellCheck={false} placeholder={defaultBase || "https://"} value={draft.base_url} onChange={(e) => set("base_url", e.target.value)} />
    </AccountField>
  )
  const formatField = multiFormat && edit ? (
    <AccountField label="接口格式" required problem={problem("format")}>
      <Select value={draft.format} onValueChange={(v) => {
        const next = String(v ?? "")
        const current = converter?.format ?? draft.format
        const nc = detail.converters.find((c) => c.auth === converter?.auth && (c.format === next || type.formats.length <= 1))
        const props = (nc?.schema as JSONSchema | undefined)?.properties ?? {}
        const saved = { ...(draft.optionsByFormat ?? {}), [current]: draft.options }
        const nextOpts = saved[next] ?? Object.fromEntries(Object.entries(draft.options).filter(([k]) => k in props))
        onDraft({ ...draft, format: next, options: nextOpts, optionsByFormat: saved })
      }} items={type.formats.map((f) => ({ value: f, label: formatLabel(f) }))}>
        <SelectTrigger className="w-56" aria-label="接口格式"><SelectValue placeholder="请选择" /></SelectTrigger>
        <SelectContent>{type.formats.map((f) => <SelectItem key={f} value={f}>{formatLabel(f)}</SelectItem>)}</SelectContent>
      </Select>
    </AccountField>
  ) : null
  const productFields = (
    <div className="grid gap-4 sm:grid-cols-2">
      {presetField}
      {billingField}
    </div>
  )
  const noCoolingField = (
    <AccountField label="关闭冷却" htmlFor="af-nocool" hint="失败后照常换号或重试，但不记冷却">
      <label className="flex w-fit cursor-pointer items-center gap-2 text-sm">
        <Checkbox id="af-nocool" checked={draft.disable_cooling} onCheckedChange={(v) => set("disable_cooling", v === true)} />
        <span>不记冷却</span>
      </label>
    </AccountField>
  )
  const optionHeaders = Array.isArray(draft.options.headers) ? draft.options.headers as HeaderRow[] : []
  const mergedHeaders: HeaderRow[] = []
  for (const row of [...optionHeaders, ...draft.headers]) {
    const name = row.name?.trim().toLowerCase()
    if (!name) { mergedHeaders.push(row); continue }
    const i = mergedHeaders.findIndex((x) => x.name?.trim().toLowerCase() === name)
    if (i >= 0) mergedHeaders[i] = row
    else mergedHeaders.push(row)
  }
  const headers = mergedHeaders.length ? mergedHeaders : undefined
  const withoutOptionHeaders = (o: Layer) => { const { headers: _h, ...rest } = o; return rest }
  const headersChanged = !!headersSchema && prune(headersSchema, headers ?? [], []) !== undefined
  const settings = converter && schema ? (
    <OptionsForm layout="dialog" schema={schema} inherited={inherited} value={draft.options} onChange={(v) => set("options", v)}
      slots={headersSchema ? {
        headers: {
          control: <RowsTable schema={headersSchema} label="请求头" own={headers} parent={[]} onChange={(rows) => onDraft({ ...draft, headers: Array.isArray(rows) ? rows as HeaderRow[] : [], options: withoutOptionHeaders(draft.options) })} />,
          own: headersChanged ? headers ?? true : undefined,
          reset: () => onDraft({ ...draft, headers: [], options: withoutOptionHeaders(draft.options) }),
        },
      } : undefined}
      extra={{
        connection: (
          <OptionField name="max_concurrency" schema={{ title: "并发数", description: "0 表示使用全局设置" }} htmlFor="af-conc"
            onReset={draft.max_concurrency === "0" ? undefined : () => set("max_concurrency", "0")}>
            <Input id="af-conc" type="number" min={0} className="h-8 w-32" placeholder="0" value={draft.max_concurrency === "0" ? "" : draft.max_concurrency}
              onChange={(e) => set("max_concurrency", e.target.value || "0")} />
          </OptionField>
        ),
      }} />
  ) : null
  return (
    <div className="grid gap-4">
      <AccountField label="名称" required htmlFor="af-id" problem={problem("id")}
        hint={edit ? "创建后不可修改" : "字母、数字、_ . -"}>
        <Input id="af-id" autoComplete="off" spellCheck={false} disabled={edit} placeholder="ag01" value={draft.id} onChange={(e) => set("id", e.target.value)} />
      </AccountField>
      <AccountField label="备注" htmlFor="af-note" problem={problem("note")}>
        <Input id="af-note" autoComplete="off" value={draft.note} onChange={(e) => set("note", e.target.value)} />
      </AccountField>
      {edit ? (
        <>
          {productFields}
          {proxyField}
          {formatField}
          {baseField}
          {queryCredFields}
          {noCoolingField}
          {settings}
        </>
      ) : (
        <>
          {productFields}
          <Button type="button" variant="ghost" size="sm" className="w-fit px-1.5" aria-expanded={expanded} onClick={() => setOpen(!open)}>
            <ChevronDownIcon data-icon="inline-start" className={cn("transition-transform", !expanded && "-rotate-90")} />更多设置
          </Button>
          {expanded ? (
            <div className="grid gap-4 border-l-2 pl-4">
              {proxyField}
              {baseField}
              {queryCredFields}
              {noCoolingField}
              {settings}
            </div>
          ) : settingProblems.length ? <p className="text-xs text-destructive">更多设置有错误</p> : null}
        </>
      )}
      {expanded && settingProblems.map((p, i) => <p key={i} className="text-xs break-words text-destructive">{p}</p>)}
      {otherProblems.map((p, i) => <p key={i} className="text-xs break-words text-destructive">{p.message}</p>)}
    </div>
  )
}
