import * as React from "react"

import { optionsText, same, type Layer } from "@/components/options-form"
import { api, type Account, type AccountCheck, type AccountSettings, type AuthKind, type Converters, type Plugin, type Problem } from "@/api/client"

export type Converter = Converters["converters"][number]

/**
 * 号的设置表单的草稿（加号第 3 步、号的“设置”对话框共用）。数字先存成文字，保存时再换。
 * 模型白名单、映射、排除模型写在号的设置（options）里，和别的插件选项同一份（概念改造报告第九节第 3 条）。
 */
export type AccountDraft = {
  id: string
  note: string
  proxy: string
  base_url: string
  format: string
  /** 平台（几个平台的插件要选）；只有一个平台的插件是空串。 */
  platform: string
  priority: string
  max_concurrency: string
  /**
   * 号自己的请求头，按表格的行存（编辑时可以有名称还空着的行，例：刚点“添加”的那一行）；保存时才换成接口的写法
   * （名称 → 值，值空表示不发），名称空的行不算。
   */
  headers: HeaderRow[]
  /** 号的设置（第 3 层）这一层写了的项。 */
  options: Layer
}

/** 请求头表格的一行（同 sdk/opt.Header）。 */
export type HeaderRow = { name?: string; value?: string; delete?: boolean }

/** 接口的请求头（名称 → 值，值空表示不发）换成表格的行。 */
export const headerRows = (m: Record<string, string>): HeaderRow[] =>
  Object.entries(m).map(([name, value]) => (value === "" ? { name, delete: true } : { name, value }))

/** 表格的行换成接口的请求头：名称空的行不算。 */
export function headerMap(rows: HeaderRow[]): Record<string, string> {
  const out: Record<string, string> = {}
  for (const r of rows) {
    if (r.name?.trim()) out[r.name.trim()] = r.delete ? "" : r.value ?? ""
  }
  return out
}

/** 新号的空草稿：名字不预填（用户 11-26 定）；几种格式的插件的格式先选第一种；平台是加号时选的（只有一个平台的插件不用选）。 */
export function emptyDraft(plugin: Plugin | undefined, platform = ""): AccountDraft {
  if (!platform && plugin?.platforms.length === 1) platform = plugin.platforms[0].name // 只有一个平台的插件：号的平台就是它
  return { id: "", note: "", proxy: "", base_url: "", format: plugin?.formats[0] ?? "", platform, priority: "0", max_concurrency: "0", headers: [], options: {} }
}

/** 已有的号的草稿：号自己写的值。max_concurrency 只在号自己写了时填（overrides 里有），否则 0 表示用配置的。 */
export function draftOf(a: Account): AccountDraft {
  const own = a.overrides.includes("max_concurrency")
  return {
    id: a.id, note: a.note, proxy: a.proxy, base_url: a.base_url, format: a.format, platform: a.platform,
    priority: String(a.priority),
    max_concurrency: own ? String(a.max_concurrency) : "0", headers: headerRows(a.headers ?? {}), options: a.settings ?? {},
  }
}

/** 草稿写成接口要的号的设置（全部项）。 */
export function settingsOf(d: AccountDraft): AccountSettings {
  return {
    note: d.note.trim(), proxy: d.proxy.trim(), base_url: d.base_url.trim(), format: d.format, platform: d.platform,
    priority: Number(d.priority) || 0,
    max_concurrency: Number(d.max_concurrency) || 0, headers: headerMap(d.headers), options: optionsText(d.options),
  }
}

/** 一项改动：给“保存前显示差异”用。 */
export type Change = { field: keyof AccountSettings; label: string; before: string; after: string }

const labels: Record<keyof AccountSettings, string> = {
  note: "备注", proxy: "代理", base_url: "地址", format: "接口格式", platform: "平台", priority: "优先级", max_concurrency: "并发数", headers: "请求头", options: "更多设置",
}

const show = (v: unknown) => {
  if (v === "" || v === undefined || v === null) return "未设置"
  if (typeof v === "object") return Object.keys(v as object).length ? JSON.stringify(v) : "未设置"
  return String(v)
}

/** 号 a 改成草稿 d 要改哪几项：只列改了的，PATCH 也只发这几项（同 rosetta account set）。 */
export function changesOf(a: Account, d: AccountDraft): { patch: AccountSettings; changes: Change[] } {
  const before = settingsOf(draftOf(a))
  const after = settingsOf(d)
  const patch: AccountSettings = {}
  const changes: Change[] = []
  for (const k of Object.keys(labels) as Array<keyof AccountSettings>) {
    let b: unknown = before[k]
    let x: unknown = after[k]
    if (k === "options") {
      if (same(a.settings ?? {}, d.options)) continue // 表单里没动：不改原文（留住注释）
      b = a.options
      x = after.options
    }
    if (same(b, x)) continue
    ;(patch as Record<string, unknown>)[k] = after[k]
    changes.push({ field: k, label: labels[k], before: show(b), after: show(x) })
  }
  return { patch, changes }
}

/** 当场查（POST /accounts/check，停手 400 毫秒后查一次）。body 为 null 时不查。返回最近一次的问题。 */
export function useLiveCheck(body: AccountCheck | null) {
  const [result, setResult] = React.useState<{ key: string; problems: Problem[] }>({ key: "", problems: [] })
  const [checking, setChecking] = React.useState(false)
  const key = body ? JSON.stringify(body) : ""
  React.useEffect(() => {
    if (!key) return
    let live = true
    const t = setTimeout(() => {
      setChecking(true)
      api.checkAccount(JSON.parse(key) as AccountCheck)
        .then((r) => { if (live) setResult({ key, problems: r.problems }) })
        .catch((err: unknown) => {
          if (live) setResult({ key, problems: [{ field: "", message: err instanceof Error ? err.message : String(err) }] })
        })
        .finally(() => { if (live) setChecking(false) })
    }, 400)
    return () => { live = false; clearTimeout(t) }
  }, [key])
  // 内容一变，旧的检查结果就不算数了；防抖 400 毫秒里和请求进行中都不能点“下一步”。
  const current = result.key === key
  return { problems: key && current ? result.problems : [], checking: !!key && (checking || !current) }
}

/** 号用的转换器：插件、认证方式对得上，插件有几种格式时格式也对得上（同后端 converterOf）。 */
export function converterOf(converters: Converter[], plugin: Plugin | undefined, auth: AuthKind, format: string) {
  if (!plugin) return undefined
  return converters.find((c) => c.plugin === plugin.id && c.auth === auth && (plugin.formats.length === 0 || c.format === format))
}
