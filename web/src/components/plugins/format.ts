import { ApiError, type PluginConflict, type PluginState } from "@/api/client"
import type { Tone } from "@/lib/tone"

/** 插件状态的文字和颜色。 */
export const statusText: Record<PluginState["status"], [string, Tone]> = {
  active: ["生效中", "green"],
  pending: ["安装中", "yellow"],
  removing: ["卸载中", "yellow"],
  removed: ["已卸载", "dim"],
}

/** 版本号的写法：上传的写版本号前 8 位；随程序带的（preset）没有版本号，是空串（网页不分来源，11-27）。 */
export function versionText(v: string) {
  return !v || v === "preset" ? "" : v.slice(0, 8)
}

/**
 * 版本一栏（插件自己的版本，用户 11-27 定）：main 是插件声明的版本，没声明时上传的写版本号前 8 位；
 * hash 是声明了版本的上传插件的版本号前 8 位（小字）。例：{main: "1.0.0", hash: ""}、{main: "1.0.1", hash: "3f9a2c1d"}。
 */
export function versionOf(s: Pick<PluginState, "plugin_version" | "version">) {
  const own = versionText(s.version)
  return { main: s.plugin_version || own, hash: s.plugin_version ? own : "" }
}

/** 比两个 x.y.z 版本：a 新返回正数，一样返回 0，a 旧返回负数。认不出的段当 0。例：compareVersions("2.1.331", "2.1.332") < 0。 */
export function compareVersions(a: string, b: string) {
  const x = a.split(".").map((n) => Number.parseInt(n, 10) || 0)
  const y = b.split(".").map((n) => Number.parseInt(n, 10) || 0)
  for (let i = 0; i < Math.max(x.length, y.length); i++) {
    const d = (x[i] ?? 0) - (y[i] ?? 0)
    if (d) return d
  }
  return 0
}

/**
 * 模拟客户端：客户端名加 client_version，例 "Claude Code 2.1.331"；latest 是检查更新查到的最新版（没查过是空串），
 * behind 是照的版本落后于它（网页标黄）。没有客户端时 text 为空串。
 */
export function clientOf(s: Pick<PluginState, "client" | "client_version" | "latest">) {
  if (!s.client) return { text: "", latest: "", behind: false }
  return {
    text: s.client_version ? `${s.client} ${s.client_version}` : s.client,
    latest: s.latest,
    behind: !!s.latest && !!s.client_version && compareVersions(s.client_version, s.latest) < 0,
  }
}

/** 上传的插件名已有（409 带 exists）：返回它的显示名；别的错返回空串。 */
export function existsOf(err: unknown) {
  if (!(err instanceof ApiError) || err.status !== 409) return ""
  const b = err.body as { exists?: string; title?: string } | null
  return b?.exists ? b.title || b.exists : ""
}

/** 卸载被挡（409）时的说明：还在用的号。 */
export function conflictText(err: unknown) {
  if (err instanceof ApiError && err.status === 409) {
    const b = err.body as PluginConflict | null
    if (b?.accounts?.length) return `${b.error}`
  }
  return err instanceof Error ? err.message : String(err)
}


/** 可安装的插件：卸载了的、随程序带的（状态 removed；上传的卸载了就不再列出）。插件页底部“可安装”列它们。 */
export const installable = (s: Pick<PluginState, "status">) => s.status === "removed"
