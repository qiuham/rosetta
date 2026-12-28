import * as React from "react"

import { AccountsPage } from "@/components/accounts-page"
import { AppSidebar, type NavBadges } from "@/components/app-sidebar"
import { ConfigBanner } from "@/components/config-banner"
import { DashboardPage } from "@/components/dashboard-page"
import { KeysPage } from "@/components/keys-page"
import { LoginPage } from "@/components/login-page"
import { RequestsPage } from "@/components/requests-page"
import { RoutingPage } from "@/components/routing-page"
import { SiteHeader } from "@/components/site-header"
import { PluginsPage } from "@/components/plugins-page"
import { UsagePage } from "@/components/usage-page"
import { UsersPage } from "@/components/users-page"
import { SidebarInset, SidebarProvider } from "@/components/ui/sidebar"
import { Toaster } from "@/components/ui/sonner"
import { Spinner } from "@/components/ui/spinner"
import { api, AuthError } from "@/api/client"
import { adminNav, homeOf, pageOf, userNav } from "@/lib/routes"
import { statusOf } from "@/components/accounts/model"
import { href, navigate, useLinkInterception, useLocation } from "@/lib/router"
import { SessionContext, type Session } from "@/lib/session"
import { setAccounts, setPlugins } from "@/lib/vendor"

type Auth =
  | { state: "checking" }
  | { state: "signed-out"; hasAdmin: boolean; message: string }
  | { state: "signed-in"; name: string; admin: boolean }

/** 问服务端现在是谁：有会话就是登录了；401 时再问库里有没有管理员，好决定登录页显示什么。 */
async function check(message = ""): Promise<Auth> {
  try {
    const me = await api.whoami()
    return { state: "signed-in", name: me.name, admin: me.admin }
  } catch (err) {
    if (!(err instanceof AuthError)) throw err
    const s = await api.setup()
    return { state: "signed-out", hasAdmin: s.has_admin, message }
  }
}

/** 侧边栏账号那一项右边的号数和红点。只有管理员要。 */
function useAccountBadge(admin: boolean, refresh: number): NavBadges {
  const [badges, setBadges] = React.useState<NavBadges>({})
  React.useEffect(() => {
    if (!admin) return
    let live = true
    api.accounts().then((a) => {
      if (!live) return
      const alert = a.accounts.some((x) => statusOf(x) === "error" || statusOf(x) === "limited")
      setBadges({ accounts: { count: a.accounts.length, alert } })
    }).catch(() => undefined)
    return () => { live = false }
  }, [admin, refresh])
  return badges
}

/** 登录以后的外壳：侧边栏、右上角图标、内容区。 */
function Shell({ session, onSignOut, onRefresh }: { session: Session; onSignOut: () => void; onRefresh: () => void }) {
  const { path } = useLocation()
  const nav = session.admin ? adminNav : userNav
  const page = pageOf(path, nav)
  const badges = useAccountBadge(session.admin, session.refresh)
  // 插件的显示名、平台由插件声明（GET /plugins），号的平台在 GET /accounts：进来时读一次，各页的插件标签、平台图标都用它。
  React.useEffect(() => {
    if (!session.admin) return
    api.plugins().then((p) => setPlugins(p.plugins, p.platforms)).catch(() => undefined)
    api.accounts().then((a) => setAccounts(a.accounts)).catch(() => undefined)
  }, [session.admin, session.refresh])
  // 地址写错或这个身份看不了（例如普通用户输了 /accounts）：换成首页，不留历史。
  React.useEffect(() => {
    if (!page) navigate(href(homeOf(nav)), true)
  }, [page, nav])
  if (!page) return null
  return (
    <SidebarProvider>
      <AppSidebar nav={nav} active={page.id} badges={badges} onSignOut={onSignOut} />
      <SidebarInset className="min-w-0">
        <SiteHeader title={page.title} onRefresh={onRefresh} />
        <main className="mx-auto flex w-full max-w-[1440px] flex-col gap-6 px-4 py-6 lg:px-6">
          {session.admin ? <ConfigBanner /> : null}
          {page.id === "dashboard" && <DashboardPage />}
          {page.id === "usage" && <UsagePage />}
          {page.id === "accounts" && <AccountsPage />}
          {page.id === "routing" && <RoutingPage />}
          {page.id === "requests" && <RequestsPage />}
          {page.id === "plugins" && <PluginsPage />}
          {page.id === "users" && <UsersPage />}
          {page.id === "keys" && <KeysPage />}
        </main>
      </SidebarInset>
    </SidebarProvider>
  )
}

/** 登录页的路径。没登录时任何地址都换成它，原来的路径放在 next 里，登录以后回去。 */
const loginPath = "/login"

/** 按登录状态改地址：没登录去 /login?next=…；登录了还在 /login 或 / 就去 next 或首页。返回“正要换地址”。 */
function useAuthRedirect(auth: Auth): boolean {
  const { path, query } = useLocation()
  React.useEffect(() => {
    if (auth.state === "signed-out" && path !== loginPath) {
      navigate(href(loginPath, { next: path === "/" ? "" : path + window.location.search }), true)
    }
    if (auth.state === "signed-in" && (path === loginPath || path === "/")) {
      const next = query.get("next")
      navigate(href(next && next.startsWith("/") && !next.startsWith("//") ? next : homeOf(auth.admin ? adminNav : userNav)), true)
    }
  }, [auth, path, query])
  return auth.state === "signed-in" && (path === loginPath || path === "/")
}

export default function App() {
  const [auth, setAuth] = React.useState<Auth>({ state: "checking" })
  useLinkInterception()
  const redirecting = useAuthRedirect(auth)
  const [fatal, setFatal] = React.useState("")
  const [refresh, setRefresh] = React.useState(0)

  const recheck = React.useCallback((message = "") => {
    check(message).then(setAuth).catch((err: unknown) => setFatal(err instanceof Error ? err.message : String(err)))
  }, [])
  React.useEffect(() => { recheck() }, [recheck])

  const expire = React.useCallback((message: string) => recheck(message), [recheck])
  const session = React.useMemo<Session | null>(
    () => auth.state === "signed-in" ? { name: auth.name, admin: auth.admin, expire, refresh } : null,
    [auth, expire, refresh],
  )

  const login = async (name: string, password: string) => {
    await api.login(name, password)
    setAuth(await check())
  }
  const logout = async () => {
    await api.logout().catch(() => undefined)
    recheck()
  }

  const toaster = <Toaster position="top-center" />
  if (fatal) {
    return <div className="flex min-h-svh items-center justify-center px-4 text-sm text-destructive">连接失败：{fatal}</div>
  }
  if (auth.state === "checking") {
    return <div className="flex min-h-svh items-center justify-center gap-2 text-sm text-muted-foreground"><Spinner />连接中…</div>
  }
  if (auth.state === "signed-out" || !session) {
    return <><LoginPage hasAdmin={auth.state === "signed-out" ? auth.hasAdmin : true} message={auth.state === "signed-out" ? auth.message : ""} onLogin={login} />{toaster}</>
  }
  if (redirecting) return null
  return (
    <SessionContext.Provider value={session}>
      <div className="min-h-svh bg-background text-foreground">
        <Shell session={session} onSignOut={() => void logout()} onRefresh={() => setRefresh((n) => n + 1)} />
        {toaster}
      </div>
    </SessionContext.Provider>
  )
}
