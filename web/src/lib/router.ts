import * as React from "react"

/**
 * 很小的路由：网页挂在 /admin/ 下（vite 的 base，即 import.meta.env.BASE_URL），地址用路径，例如 /admin/accounts、
 * /admin/requests?account=cx02。
 * 页面里说的路径（pageOf、useLocation 的 path）不带这个前缀，例如 /accounts；真的地址（<a href>、navigate 的参数）
 * 一律用 href() 拼，它加上前缀。
 * 网页内的 <a href> 由 App 里的 useLinkInterception 接住，不整页刷新。
 * 服务端对 /admin/ 下没有对应文件的 GET 一律回 index.html（admin.go 的 page），刷新任何一页都能打开。
 */

/** 网页的前缀，不带结尾的 /，例如 /admin。 */
const base = import.meta.env.BASE_URL.replace(/\/$/, "")

const listeners = new Set<() => void>()

function subscribe(fn: () => void) {
  listeners.add(fn)
  window.addEventListener("popstate", fn)
  return () => {
    listeners.delete(fn)
    window.removeEventListener("popstate", fn)
  }
}

const snapshot = () => window.location.pathname + window.location.search

/**
 * 离开当前页前要问一句的页面（例：插件详情页有未保存的设置）登记的拦截：返回真表示先拦下，它自己问用户，
 * 用户确认后调 go 真的走。同一时刻只有一个；返回的函数取消登记。
 */
let leaveGuard: ((go: () => void) => boolean) | null = null

export function setLeaveGuard(g: (go: () => void) => boolean) {
  leaveGuard = g
  return () => {
    if (leaveGuard === g) leaveGuard = null
  }
}

/** 换地址。to 是 href() 拼出的地址。replace 为真时不留历史（例如没权限跳回首页）。登记了离开拦截时先问它。 */
export function navigate(to: string, replace = false) {
  if (to === snapshot()) return
  const go = () => {
    window.history[replace ? "replaceState" : "pushState"](null, "", to)
    listeners.forEach((fn) => fn())
  }
  if (leaveGuard?.(() => { leaveGuard = null; go() })) return
  go()
}

/** 去掉网页的前缀：/admin/requests → /requests，/admin/ → /。不在网页下的地址返回 null。 */
function appPath(pathname: string): string | null {
  if (pathname === base || pathname === `${base}/`) return "/"
  return pathname.startsWith(`${base}/`) ? pathname.slice(base.length) : null
}

/** 当前地址：path 是 /requests 这样不带前缀的路径，query 是查询串。 */
export function useLocation() {
  const current = React.useSyncExternalStore(subscribe, snapshot)
  return React.useMemo(() => {
    const url = new URL(current, window.location.origin)
    return { path: appPath(url.pathname) ?? "/", query: url.searchParams }
  }, [current])
}

/** 不归网页管的路径：管理接口。 */
const apiPrefix = `${base}/api/`

/** 接住网页内的链接点击，改成 navigate。新标签页、带修饰键、外站和接口地址照常。 */
export function useLinkInterception() {
  React.useEffect(() => {
    const onClick = (e: MouseEvent) => {
      if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return
      const a = (e.target as Element | null)?.closest?.("a")
      if (!a || a.target || a.hasAttribute("download")) return
      const url = new URL(a.href, window.location.href)
      if (url.origin !== window.location.origin || appPath(url.pathname) === null || url.pathname.startsWith(apiPrefix)) return
      e.preventDefault()
      navigate(url.pathname + url.search)
    }
    document.addEventListener("click", onClick)
    return () => document.removeEventListener("click", onClick)
  }, [])
}

/** 拼地址：加上网页的前缀，空值不写。例子：href("/requests", { account: "cx02" }) → /admin/requests?account=cx02。 */
export function href(path: string, params: Record<string, string | number | undefined | null> = {}) {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null && v !== "") q.set(k, String(v))
  const s = q.toString()
  return s ? `${base}${path}?${s}` : base + path
}
