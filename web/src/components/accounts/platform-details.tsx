import * as React from "react"

import { AuthError, api } from "@/api/client"
import { StoreContext, type Entry } from "@/components/accounts/platform"
import { useSession } from "@/lib/session"

/** 账号页的根：进了页面就把平台的详情按需读进来（谁要用谁调 usePlatformDetail，见 platform.ts）。 */
export function PlatformDetails({ children }: { children: React.ReactNode }) {
  const { expire } = useSession()
  const [entries, setEntries] = React.useState<Record<string, Entry>>({})
  const reading = React.useRef(new Set<string>())
  const alive = React.useRef(true)
  React.useEffect(() => {
    alive.current = true
    return () => { alive.current = false }
  }, [])
  const read = React.useCallback((name: string) => {
    reading.current.add(name)
    const put = (e: Entry) => {
      reading.current.delete(name)
      if (alive.current) setEntries((s) => ({ ...s, [name]: e }))
    }
    api.typeDetail("platform", name).then(
      (detail) => put({ detail, error: "" }),
      (err: unknown) => (err instanceof AuthError ? expire(err.message) : put({ detail: null, error: err instanceof Error ? err.message : String(err) })),
    )
  }, [expire])
  const ensure = React.useCallback((name: string) => {
    if (name && !reading.current.has(name) && !entries[name]) read(name)
  }, [entries, read])
  const retry = React.useCallback((name: string) => {
    if (!reading.current.has(name)) read(name)
  }, [read])
  const store = React.useMemo(() => ({ entries, ensure, retry }), [entries, ensure, retry])
  return <StoreContext.Provider value={store}>{children}</StoreContext.Provider>
}
