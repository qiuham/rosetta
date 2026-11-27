import * as React from "react"

/**
 * 记在浏览器里的页面选择（布局、筛选、藏的列）。读不到、存不了（无痕窗口）时只在这一页里记住。
 * fix 把读到的旧值修成现在能用的（例如以前存的排序方式已经没有了）。
 * 例：const [view, setView] = useStored("rosetta.plugins.view", { layout: "cards" })；setView({ layout: "list" })。
 */
export function useStored<T extends object>(key: string, defaults: T, fix?: (v: T) => T) {
  const [value, setValue] = React.useState<T>(() => {
    try {
      const v = { ...defaults, ...(JSON.parse(localStorage.getItem(key) ?? "{}") as Partial<T>) }
      return fix ? fix(v) : v
    } catch {
      return defaults
    }
  })
  const patch = React.useCallback((p: Partial<T>) => setValue((v) => {
    const next = { ...v, ...p }
    try {
      localStorage.setItem(key, JSON.stringify(next))
    } catch {
      // 无痕窗口不让存：只在这一页里记住。
    }
    return next
  }), [key])
  return [value, patch, setValue] as const
}
