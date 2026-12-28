import * as React from "react"
import { ChevronDownIcon } from "lucide-react"

import type { AccountDraft, Converter, HeaderRow } from "@/components/accounts/draft"
import { PlatformIcon } from "@/components/plugin-tag"
import { Field as OptionField, fillOriginals, inheritedOf, OptionsForm, RowsTable, type JSONSchema, type Layer } from "@/components/options-form"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Field as ShadField, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import type { Plugin, Problem } from "@/api/client"
import { cn } from "@/lib/utils"

function Field({ label, hint, problem, children, htmlFor, required }: {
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
 * 号的设置表单（设计稿第一节第 3 步、第二节“设置”）：基本信息，加设置表单（同插件详情页的 OptionsForm：同一套分组和控件，
 * 对话框里目录收成顶上一排分组按钮）。加号和号的“设置”对话框用同一套；加号时设置表单收在“更多设置”里。
 * 上一层是插件设置（含插件默认值）：空着的项显示上一层的值（灰色），只把改了的写进号的设置。
 * mode=edit 时插件、认证方式只读（父组件显示），名字不能改。
 */
export function AccountForm({ mode, plugin, converter, draft, onDraft, problems }: {
  mode: "new" | "edit"
  plugin: Plugin
  converter: Converter | undefined
  draft: AccountDraft
  onDraft: (d: AccountDraft) => void
  problems: Problem[]
}) {
  const [open, setOpen] = React.useState(false)
  const set = <K extends keyof AccountDraft>(k: K, v: AccountDraft[K]) => onDraft({ ...draft, [k]: v })
  const problem = (f: string) => problems.filter((p) => p.field === f).map((p) => p.message).join("；")
  const schema = converter?.schema as JSONSchema | undefined
  // 默认值：第 1 层默认值叠上插件设置，空着的长文字填上官方原文（框里直接放原文，灰色）。
  const inherited: Layer = fillOriginals(inheritedOf(schema, converter?.defaults, plugin.settings.options), converter?.originals)
  const edit = mode === "edit"
  const multiFormat = plugin.formats.length > 0
  const multi = plugin.platforms.length > 1
  // 地址留空时用的：插件设置的，否则插件这个格式的默认地址（同后端 resolved；默认地址归插件，v5-deepseek）。
  // 格式：几种格式的插件是号选的；一种格式的是转换器的。
  const fmt = multiFormat ? draft.format : converter?.format ?? ""
  const defaultBase = plugin.settings.base_url || (fmt ? plugin.base_urls[fmt] : "") || ""
  const otherProblems = problems.filter((p) => !["id", "note", "proxy", "base_url", "format", "platform", "max_concurrency", "headers", "options"].includes(p.field))
  const headersSchema = schema?.properties?.headers
  const settingProblems = ["options", "headers", "max_concurrency"].map(problem).filter(Boolean)
  const connectionProblems = ["proxy", "base_url"].map(problem).filter(Boolean)
  const expanded = edit || open || connectionProblems.length > 0
  const proxyField = (
    <Field label="代理" htmlFor="af-proxy" problem={problem("proxy")} hint="留空不使用代理">
      <Input id="af-proxy" autoComplete="off" spellCheck={false} placeholder="socks5://127.0.0.1:1080" value={draft.proxy} onChange={(e) => set("proxy", e.target.value)} />
    </Field>
  )
  const baseField = (
    <Field label="地址" required={!defaultBase} htmlFor="af-base" problem={problem("base_url")} hint={defaultBase ? "留空则使用默认地址" : undefined}>
      <Input id="af-base" autoComplete="off" spellCheck={false} placeholder={defaultBase || "https://"} value={draft.base_url} onChange={(e) => set("base_url", e.target.value)} />
    </Field>
  )
  const platformField = multi && !edit ? (
    <Field label="平台" required problem={problem("platform")}>
      <Select value={draft.platform} onValueChange={(v) => set("platform", String(v ?? ""))} items={plugin.platforms.map((p) => ({ value: p.name, label: p.title }))}>
        <SelectTrigger className="w-56" aria-label="平台"><SelectValue placeholder="请选择" /></SelectTrigger>
        <SelectContent>
          {plugin.platforms.map((p) => <SelectItem key={p.name} value={p.name}><PlatformIcon platform={p} />{p.title}</SelectItem>)}
        </SelectContent>
      </Select>
    </Field>
  ) : null
  const formatField = multiFormat ? (
    <Field label="接口格式" required problem={problem("format")}>
      <Select value={draft.format} onValueChange={(v) => set("format", String(v ?? ""))} items={plugin.formats.map((f) => ({ value: f, label: f }))}>
        <SelectTrigger className="w-56" aria-label="接口格式"><SelectValue placeholder="请选择" /></SelectTrigger>
        <SelectContent>{plugin.formats.map((f) => <SelectItem key={f} value={f}>{f}</SelectItem>)}</SelectContent>
      </Select>
    </Field>
  ) : null
  const noCoolingField = (
    <Field label="关闭冷却" htmlFor="af-nocool" hint="失败后照常换号或重试，但不记冷却">
      <label className="flex w-fit cursor-pointer items-center gap-2 text-sm">
        <Checkbox id="af-nocool" checked={draft.disable_cooling} onCheckedChange={(v) => set("disable_cooling", v === true)} />
        <span>不记冷却</span>
      </label>
    </Field>
  )
  const settings = converter && schema ? (
    <OptionsForm layout="dialog" schema={schema} inherited={inherited} official={fillOriginals(converter.defaults, converter.originals)}
      value={draft.options} onChange={(v) => set("options", v)}
      slots={headersSchema ? {
        headers: <RowsTable schema={headersSchema} label="请求头" own={draft.headers.length ? draft.headers : undefined}
          parent={inherited.headers} onChange={(rows) => set("headers", Array.isArray(rows) ? rows as HeaderRow[] : [])} />,
      } : undefined}
      extra={{
        connection: (
          <OptionField name="max_concurrency" schema={{ title: "并发数", description: "0 表示使用全局设置" }} htmlFor="af-conc">
            <Input id="af-conc" type="number" min={0} className="h-8 w-32" placeholder="0" value={draft.max_concurrency === "0" ? "" : draft.max_concurrency}
              onChange={(e) => set("max_concurrency", e.target.value || "0")} />
          </OptionField>
        ),
      }} />
  ) : null
  return (
    <div className="grid gap-4">
      <Field label="名称" required htmlFor="af-id" problem={problem("id")}
        hint={edit ? "创建后不可修改" : "字母、数字、_ . -"}>
        <Input id="af-id" autoComplete="off" spellCheck={false} disabled={edit} placeholder="ag01" value={draft.id} onChange={(e) => set("id", e.target.value)} />
      </Field>
      <Field label="备注" htmlFor="af-note" problem={problem("note")}>
        <Input id="af-note" autoComplete="off" value={draft.note} onChange={(e) => set("note", e.target.value)} />
      </Field>
      {edit ? (
        <>
          {proxyField}
          {platformField}
          {formatField}
          {baseField}
          {noCoolingField}
          {settings}
        </>
      ) : (
        <>
          {platformField}
          {formatField}
          <Button type="button" variant="ghost" size="sm" className="w-fit px-1.5" aria-expanded={expanded} onClick={() => setOpen(!open)}>
            <ChevronDownIcon data-icon="inline-start" className={cn("transition-transform", !expanded && "-rotate-90")} />更多设置
          </Button>
          {expanded ? (
            <div className="grid gap-4 border-l-2 pl-4">
              {proxyField}
              {baseField}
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
