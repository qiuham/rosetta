import { createContext, useContext } from "react"

/** 登录以后各页共用的东西。接口客户端直接用 api/client 的 api。 */
export type Session = {
  /** 当前登录的用户。 */
  name: string
  /** 是不是管理员：决定导航和页面。普通用户只看自己的 key 和用量。 */
  admin: boolean
  /** 收到 AuthError 时调它：回登录页，显示 message。 */
  expire: (message: string) => void
  /** 右上角“刷新”按一下加一；useLoad 跟着重新读。 */
  refresh: number
}

export const SessionContext = createContext<Session | null>(null)

export function useSession(): Session {
  const s = useContext(SessionContext)
  if (!s) throw new Error("useSession 要在登录以后用")
  return s
}
