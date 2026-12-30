import * as React from "react"

import type { AuthKind, BillingKind, Converter, PresetDoc, TypeDetail, TypeItem } from "@/api/client"

/**
 * 平台详情（GET /api/types/platform/{name}）：这个平台的转换器的选项说明（schema、defaults、originals）和平台设置（第 2 层）。
 * 号的设置表单要按平台、认证方式、格式找转换器，地址留空时用平台设置的地址：账号页按需读（PlatformDetails 存着），
 * 读到的留在账号页这一趟里（卡片上的“自定义 N 项”、设置对话框、加号对话框共用一份）；重进账号页重新读。
 */
export type Entry = { detail: TypeDetail | null; error: string }
export type Store = { entries: Record<string, Entry>; ensure: (name: string) => void; retry: (name: string) => void }

export const StoreContext = React.createContext<Store>({ entries: {}, ensure: () => {}, retry: () => {} })

/** 全部读到的平台详情和“读某一个”的函数（账号页给有自定义设置的号补选项中文名用）。 */
export const usePlatformDetails = () => React.useContext(StoreContext)

/** 一个平台的详情：还没有（正在读）时 detail 是 null；读失败时 error 是原因，retry 再读一次。 */
export function usePlatformDetail(name: string): { detail: TypeDetail | null; error: string; retry: () => void } {
  const { entries, ensure, retry } = React.useContext(StoreContext)
  React.useEffect(() => { ensure(name) }, [name, ensure])
  return { detail: entries[name]?.detail ?? null, error: entries[name]?.error ?? "", retry: () => retry(name) }
}

/** 号用的转换器：平台的、认证方式对得上，平台有几种格式时格式也对得上（同后端 converterOf）。 */
export function converterOf(detail: TypeDetail | null | undefined, auth: AuthKind, format: string): Converter | undefined {
  if (!detail) return undefined
  return detail.converters.find((c) => c.auth === auth && (detail.type.formats.length <= 1 || c.format === format))
}

/** 地址留空时用的：平台设置的，否则平台这个格式的默认地址（只有一种格式、号上没写格式时用那一种；同后端 resolved）。 */
const baseURLField: Record<string, string> = { claude: "base_url_claude", chat: "base_url_chat", responses: "base_url_responses", antigravity: "base_url_antigravity" }

export function defaultBaseOf(detail: TypeDetail, type: TypeItem = detail.type, format = "", preset = ""): string {
  const value = detail.settings.value ?? {}
  const f = format || type.formats[0] || ""
  const own = value[baseURLField[f]] || value.base_url
  const pr = preset ? type.presets?.find((p) => p.id === preset) : undefined
  return (typeof own === "string" ? own : "") || pr?.base_urls[f] || type.base_urls[f] || type.base_urls[type.formats[0] ?? ""] || ""
}

/**
 * 按认证方式和接口格式挑默认产品预设，和后端推断一致：优先地址等于平台该格式默认地址的预设；
 * 同一地址对应多个预设（例 MiniMax 订阅和按量）时保守选按量，不按登记顺序猜订阅。只返回支持这个认证方式的预设。
 */
export function defaultPresetFor(type: TypeItem, auth: AuthKind, format = ""): PresetDoc | undefined {
  const f = format || type.formats[0] || ""
  const compat = (type.presets ?? []).filter((p) => p.modes.some((m) => m.auth === auth))
  if (!compat.length) return undefined
  const base = type.base_urls?.[f] ?? ""
  const addr = base ? compat.filter((p) => (p.base_urls?.[f] ?? "") === base) : []
  const cands = addr.length ? addr : compat
  if (cands.length === 1) return cands[0]
  return cands.find((p) => p.modes.some((m) => m.auth === auth && m.billing === "metered")) ?? cands[0]
}

/** 预设/认证方式下允许的计费方式（没有预设时给两种）。 */
export function billingModesOf(type: TypeItem, auth: AuthKind, preset: string): BillingKind[] {
  const pr = preset ? type.presets?.find((p) => p.id === preset) : undefined
  const modes = pr?.modes.filter((m) => m.auth === auth).map((m) => m.billing) ?? []
  if (modes.length) return [...new Set(modes)]
  return auth === "oauth" ? ["subscription"] : ["metered"]
}
