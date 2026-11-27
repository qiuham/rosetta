import * as React from "react"

import type { PlatformDoc } from "@/api/client"

/**
 * 插件和平台目录（GET /api/plugins 的 plugins、platforms）。插件是动态的（能上传、能卸载、能改适用平台），网页不写死：
 *   - setPlugins 记下（进管理页时读一次 /plugins，账号页、插件页每次读 /plugins 时也更新）；还没读到时显示平台名本身、没有图标。
 *   - 别处一律按平台显示：标签是“平台图标 + 平台名”，颜色是平台的颜色。平台的样子取平台目录（不跟着插件的适用平台变）。
 *   - 一个平台可以有几个插件（11-27）：添加账号选了平台，几个插件适用时再选插件。
 */
type PluginMeta = { name: string; platforms: PlatformDoc[] }

let plugins = new Map<string, PluginMeta>()
/** 平台名 → 平台，按插件的先后、插件里平台的先后。 */
let platforms = new Map<string, PlatformDoc>()
/** 号名 → 号的平台（请求记录、统计按号显示图标用；号删了就没有）。 */
let accounts = new Map<string, string>()
let version = 0
const listeners = new Set<() => void>()
const notify = () => {
  version++
  for (const l of listeners) l()
}

/** 记下插件的名称、适用平台（GET /api/plugins 的 plugins）和平台目录（同一个回复的 platforms）。 */
export function setPlugins(list: Array<{ id: string; name: string; platforms?: PlatformDoc[] }>, catalog: PlatformDoc[]) {
  const next = new Map(list.map((p) => [p.id, { name: p.name, platforms: p.platforms ?? [] }]))
  const nextPlatforms = new Map(catalog.map((pf) => [pf.name, pf]))
  for (const p of next.values()) for (const pf of p.platforms) if (!nextPlatforms.has(pf.name)) nextPlatforms.set(pf.name, pf)
  const same = next.size === plugins.size && [...next].every(([k, v]) => JSON.stringify(plugins.get(k)) === JSON.stringify(v))
    && JSON.stringify([...nextPlatforms.keys()]) === JSON.stringify([...platforms.keys()])
  if (same) return
  plugins = next
  platforms = nextPlatforms
  notify()
}

/** 插件 id 的名称；没读到时是 id 本身。 */
export function pluginName(id: string) {
  return plugins.get(id)?.name ?? id
}

/** 记下每个号的平台（GET /api/accounts）。 */
export function setAccounts(list: Array<{ id: string; platform: string }>) {
  const next = new Map(list.map((a) => [a.id, a.platform]))
  if (next.size === accounts.size && [...next].every(([k, v]) => accounts.get(k) === v)) return
  accounts = next
  notify()
}

/** 插件、平台、号的平台变了时让组件重画。 */
export function usePlugins() {
  return React.useSyncExternalStore((cb) => {
    listeners.add(cb)
    return () => { listeners.delete(cb) }
  }, () => version)
}

/** 平台目录里的平台 name；没读到、没有这个平台时 undefined。 */
export function platformDoc(name: string | undefined): PlatformDoc | undefined {
  return name ? platforms.get(name) : undefined
}

/** 平台显示的名字：平台的 title；没读到时写平台名本身；空串（没尝试的请求）写“-”。 */
export function platformLabel(name: string | undefined) {
  if (!name) return "-"
  return platforms.get(name)?.title || name
}

/** 平台目录：全部平台，按插件的先后、插件里平台的先后。 */
export function allPlatforms(): PlatformDoc[] {
  return [...platforms.values()]
}

/** 号 id 的平台名；号不在（删了、还没读到）时空串。 */
export function accountPlatform(id: string) {
  return accounts.get(id) ?? ""
}

/** 中性色：没读到的平台。 */
export const neutral = "var(--muted-foreground)"

/** 平台的颜色（CSS 值）：图表填色、标签栏的圆点用它；没读到时中性色。 */
export function platformColor(name: string | undefined) {
  return platformDoc(name)?.color ?? neutral
}
