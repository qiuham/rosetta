import * as React from "react"

import type { PresetDoc, TypeItem } from "@/api/client"

// 接入目录按种类分开，同名平台和客户端互不覆盖。
let platforms = new Map<string, TypeItem>()
let clients: TypeItem[] = []
/** 号名 → 号的平台（请求记录、统计按号显示图标用；号删了就没有）。 */
let accounts = new Map<string, string>()
let version = 0
const listeners = new Set<() => void>()
const notify = () => {
  version++
  for (const l of listeners) l()
}

export function setTypes(list: TypeItem[]) {
  const next = list.filter((t) => t.kind === "platform")
  const nextClients = list.filter((t) => t.kind === "client")
  if (JSON.stringify(next) === JSON.stringify([...platforms.values()]) && JSON.stringify(nextClients) === JSON.stringify(clients)) return
  platforms = new Map(next.map((t) => [t.name, t]))
  clients = nextClients
  notify()
}

export function useClients() {
  useTypes()
  return clients
}

/** 记下每个号的平台（GET /api/accounts）。 */
export function setAccounts(list: Array<{ id: string; platform: string }>) {
  const next = new Map(list.map((a) => [a.id, a.platform]))
  if (next.size === accounts.size && [...next].every(([k, v]) => accounts.get(k) === v)) return
  accounts = next
  notify()
}

/** 接入目录或账号归属变了时让组件重画。 */
export function useTypes() {
  return React.useSyncExternalStore((cb) => {
    listeners.add(cb)
    return () => { listeners.delete(cb) }
  }, () => version)
}

/** 平台目录里的平台 name；没读到、没有这个平台时 undefined。 */
export function platformDoc(name: string | undefined): TypeItem | undefined {
  return name ? platforms.get(name) : undefined
}

/** 平台显示的名字：平台的 title；没读到时写平台名本身；空串（没尝试的请求）写“-”。 */
export function platformLabel(name: string | undefined) {
  if (!name) return "-"
  return platforms.get(name)?.title || name
}

/** 平台目录：全部平台，按登记顺序。 */
export function allPlatforms(): TypeItem[] {
  return [...platforms.values()]
}

/** 平台下的产品预设。 */
export function presetDoc(platform: string | undefined, preset: string | undefined): PresetDoc | undefined {
  if (!platform || !preset) return undefined
  return platforms.get(platform)?.presets?.find((p) => p.id === preset)
}

/** 产品预设的显示名；没有预设时写预设 ID 本身。 */
export function presetLabel(platform: string | undefined, preset: string | undefined) {
  if (!preset) return ""
  return presetDoc(platform, preset)?.title || preset
}

/** 平台预设的查询驱动：有没有需要额外 OAuth 授权的查询（百炼阿里云 OAuth、MiniMax 套餐 OAuth）。 */
export function presetNeedsQueryCredential(platform: string, preset: string | undefined) {
  const d = presetDoc(platform, preset)
  return !!d && (d.usage_driver === "aliyun_oauth_quota" || d.usage_driver === "minimax_quota")
}

/** 号 id 的平台名；号不在（删了、还没读到）时空串。 */
export function accountPlatform(id: string) {
  return accounts.get(id) ?? ""
}

/** 中性色：没读到的平台。 */
export const neutral = "var(--muted-foreground)"

const formatNames: Record<string, string> = {
  chat: "Chat Completions",
  claude: "Messages",
  responses: "Responses",
  antigravity: "Antigravity",
}

/** 接口格式的显示名：用官方接口名，不露内部键（chat、claude、responses）。 */
export function formatLabel(format: string) {
  return formatNames[format] ?? format
}

/** 平台的颜色（CSS 值）：图表填色、标签栏的圆点用它；没读到时中性色。 */
export function platformColor(name: string | undefined) {
  return platformDoc(name)?.color ?? neutral
}
