import * as React from "react"

import { api, type HarnessDoc } from "@/api/client"

/**
 * 客户端目录（GET /api/harnesses，11-30 加，和平台目录对称）：登录以后读一次记下，插件页、请求记录、“使用密钥”共用。
 * 还没读到时显示客户端名本身、没有图标。插件页改了适用客户端以后调 reloadHarnesses 重读（接它的插件的格式会变）。
 */
let harnesses: HarnessDoc[] = []
let loading: Promise<void> | null = null
const listeners = new Set<() => void>()

function load() {
  loading ??= api.harnesses().then((r) => {
    harnesses = r.harnesses
    listeners.forEach((fn) => fn())
  }).catch(() => { loading = null })
  return loading
}

/** 重读客户端目录。 */
export function reloadHarnesses() {
  loading = null
  return load()
}

/** 客户端目录；第一次用时去读，读到后重画。 */
export function useHarnesses(): HarnessDoc[] {
  const [, bump] = React.useReducer((n: number) => n + 1, 0)
  React.useEffect(() => {
    listeners.add(bump)
    void load()
    return () => { listeners.delete(bump) }
  }, [])
  return harnesses
}

/** 名字是 name 的客户端；没读到、目录里没有时是 undefined。 */
export function harnessDoc(name: string | undefined): HarnessDoc | undefined {
  return name ? harnesses.find((h) => h.name === name) : undefined
}
