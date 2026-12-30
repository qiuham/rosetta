import * as React from "react"

import { AuthError } from "@/api/client"
import { useSession } from "@/lib/session"

export type Loaded<T> = {
  data: T | null
  error: string
  loading: boolean
  reload: () => void
  /** 写操作拿到新数据后直接替换，不用再发一次 GET。 */
  update: (value: T) => void
}

/**
 * 进页面时调一次 load，reload 再调，右上角“刷新”也让它重调。收到 AuthError 时回登录页；别的错误放在 error 里给页面显示。
 * load 变了也重新调，所以要用 useCallback 包好。重新读的时候 data 留着上一次的，不闪。
 */
export function useLoad<T>(load: () => Promise<T>): Loaded<T> {
  const { expire, refresh } = useSession()
  const [data, setData] = React.useState<T | null>(null)
  const [error, setError] = React.useState("")
  const [loading, setLoading] = React.useState(true)
  const [tick, setTick] = React.useState(0)
  React.useEffect(() => {
    let live = true
    load().then((value) => {
      if (!live) return
      setData(value)
      setError("")
    }).catch((err: unknown) => {
      if (!live) return
      if (err instanceof AuthError) expire(err.message)
      else setError(err instanceof Error ? err.message : String(err))
    }).finally(() => {
      if (live) setLoading(false)
    })
    return () => { live = false }
  }, [load, expire, tick, refresh])
  const reload = React.useCallback(() => {
    setLoading(true)
    setTick((n) => n + 1)
  }, [])
  const update = React.useCallback((value: T) => {
    setData(value)
    setError("")
  }, [])
  return { data, error, loading, reload, update }
}

/** 把一个会抛 AuthError 的操作包一下：AuthError 回登录页，别的错误照常抛给调用方。 */
export function useGuard() {
  const { expire } = useSession()
  return React.useCallback(async <T,>(fn: () => Promise<T>): Promise<T> => {
    try {
      return await fn()
    } catch (err) {
      if (err instanceof AuthError) expire(err.message)
      throw err
    }
  }, [expire])
}
