/**
 * 管理接口的客户端：照 api/contract.ts 一个接口一个函数。
 * 登录靠会话 cookie（HttpOnly，脚本读不到），浏览器同源请求自动带上；网页自己不存任何凭证。
 * 模拟模式（npm run dev:mock）下由 src/mocks 在浏览器里拦截同样的地址，这里不用改。
 */
import type * as C from "@/api/contract"

export type * from "@/api/contract"

/** 401：没登录、会话过期或被踢掉。页面收到它就回登录页。 */
export class AuthError extends Error {
  status: number
  constructor(status: number, message: string) {
    super(message)
    this.status = status
  }
}

/** 别的错误：带状态码，页面按需要区分（例如 409 已有、404 没有）。body 是解出来的正文。 */
export class ApiError extends Error {
  status: number
  body: unknown
  constructor(status: number, message: string, body: unknown) {
    super(message)
    this.status = status
    this.body = body
  }
}

const base = `${import.meta.env.BASE_URL}api`

async function call<T>(method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(base + path, {
    method,
    credentials: "same-origin",
    headers: body === undefined ? {} : { "Content-Type": "application/json" },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  if (res.status === 204) return undefined as T
  const text = await res.text()
  let data: unknown = null
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    data = null
  }
  const message = (data as C.ErrorBody | null)?.error ?? `${res.status} ${res.statusText}`
  if (res.status === 401 && path !== "/login") throw new AuthError(res.status, message)
  if (!res.ok) throw new ApiError(res.status, message, data)
  return data as T
}

/** multipart 上传（字段 file，另加 fields）。浏览器自己写 Content-Type 和边界。 */
async function upload<T>(path: string, file: File, fields: Record<string, string> = {}): Promise<T> {
  const form = new FormData()
  for (const [k, v] of Object.entries(fields)) form.set(k, v)
  form.set("file", file)
  const res = await fetch(base + path, { method: "POST", credentials: "same-origin", body: form })
  const text = await res.text()
  let data: unknown = null
  try {
    data = text ? JSON.parse(text) : null
  } catch {
    data = null
  }
  const message = (data as C.ErrorBody | null)?.error ?? `${res.status} ${res.statusText}`
  if (res.status === 401) throw new AuthError(res.status, message)
  if (!res.ok) throw new ApiError(res.status, message, data)
  return data as T
}

const seg = encodeURIComponent

/** 把对象写成查询串，空值不写。 */
function query(params: Record<string, string | number | undefined | null>) {
  const q = new URLSearchParams()
  for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null && v !== "") q.set(k, String(v))
  const s = q.toString()
  return s ? `?${s}` : ""
}

export type StatsQuery = {
  range?: C.Range
  from?: string
  to?: string
  by: C.StatsBy
  platform?: string
  model?: string
  account?: string
  user?: string
  key?: string
  limit?: number
  metrics?: 1
}

/** 管理接口。没登录或会话失效时抛 AuthError，别的错误抛 ApiError。 */
export const api = {
  setup: () => call<C.Setup>("GET", "/setup"),
  login: (name: string, password: string) => call<void>("POST", "/login", { name, password } satisfies C.LoginRequest),
  logout: () => call<void>("POST", "/logout"),
  whoami: () => call<C.Me>("GET", "/whoami"),
  changeMyPassword: (b: C.ChangeMyPassword) => call<void>("PUT", "/me/password", b),

  overview: () => call<C.Overview>("GET", "/overview"),
  dashboard: (range: C.Range) => call<C.Dashboard>("GET", `/dashboard${query({ range })}`),
  stats: (q: StatsQuery) => call<C.Stats>("GET", `/stats${query(q)}`),
  availability: (span: "90d" | "24h", platform?: string, by?: "account") => call<C.Availability>("GET", `/availability${query({ span, platform, by })}`),

  accounts: () => call<C.Accounts>("GET", "/accounts"),
  /** credentials 是凭据 JSON 的原文，格式同 rosetta account add --credentials 的文件（API key 号写 {"api_key": "…"}）。 */
  addAccount: (b: C.ImportAccount) => call<{ id: string }>("POST", "/accounts", b),
  updateAccount: (id: string, b: C.AccountUpdate) => call<void>("PATCH", `/accounts/${seg(id)}`, b),
  deleteAccount: (id: string) => call<void>("DELETE", `/accounts/${seg(id)}`),
  batchAccounts: (b: C.AccountBatch) => call<C.AccountBatchResult>("POST", "/accounts/batch", b),
  accountModels: (id: string) => call<C.AccountModels>("GET", `/accounts/${seg(id)}/models`),
  syncAccount: (id: string) => call<C.AccountModels>("POST", `/accounts/${seg(id)}/sync`),
  checkAccount: (b: C.AccountCheck) => call<C.CheckResult>("POST", "/accounts/check", b),
  previewImport: (b: C.ImportBody) => call<C.ImportRows>("POST", "/accounts/import/preview", b),
  importAccounts: (b: C.ImportBody) => call<C.ImportRows>("POST", "/accounts/import", b),
  suggestedMap: (plugin: string, account?: string) => call<C.SuggestedMap>("GET", `/suggested-map${query({ plugin, account })}`),
  probeAccount: (id: string) => call<C.ProbeResult>("POST", `/accounts/${seg(id)}/probe`),
  useCard: (id: string) => call<C.CardResult>("POST", `/accounts/${seg(id)}/use-card`),
  testAccount: (id: string, model?: string) => call<C.TestResult>("POST", `/accounts/${seg(id)}/test`, { model: model ?? "" } satisfies C.TestRequest),
  refreshAccount: (id: string) => call<C.RefreshResult>("POST", `/accounts/${seg(id)}/refresh`),
  oauthStart: (b: C.OAuthStart) => call<C.OAuthStarted>("POST", "/oauth/start", b),
  oauthFinish: (b: C.OAuthFinish) => call<C.OAuthFinished>("POST", "/oauth/finish", b),

  routingRules: () => call<C.RoutingRules>("GET", "/routing/rules"),
  addRoutingRule: (b: C.RoutingRuleInput) => call<C.RoutingRules>("POST", "/routing/rules", b),
  updateRoutingRule: (id: number, b: C.RoutingRuleInput) => call<C.RoutingRules>("PUT", `/routing/rules/${id}`, b),
  deleteRoutingRule: (id: number) => call<C.RoutingRules>("DELETE", `/routing/rules/${id}`),
  reorderRoutingRules: (ids: number[]) => call<C.RoutingRules>("POST", "/routing/rules/reorder", { ids }),
  simulateRouting: (model: string) => call<C.RoutingSimulation>("POST", "/routing/simulate", { model }),

  requests: (filter: C.RequestFilter, cursor?: string, limit = 50, summary = true) =>
    call<C.RequestPage>("GET", `/requests${query({ ...filter, cursor, limit, summary: summary ? undefined : 0 })}`),
  request: (seq: number) => call<C.RequestDetail>("GET", `/requests/${seq}`),

  plugins: () => call<C.Plugins>("GET", "/plugins"),
  sync: (plugin?: string) => call<C.Plugins>("POST", `/sync${query({ plugin })}`),
  plugin: (name: string) => call<C.PluginDetail>("GET", `/plugins/${seg(name)}`),
  /** replace 为真：插件名已有时替换（先不带它传，回 409 {exists, title} 时问用户）。 */
  uploadPlugin: (file: File, replace: boolean) => upload<C.PluginVersion>("/plugins", file, replace ? { replace: "true" } : {}),
  removePlugin: (name: string) => call<void>("DELETE", `/plugins/${seg(name)}`),
  installPlugin: (id: string) => call<void>("POST", `/plugins/${seg(id)}/install`),
  updatePlugin: (id: string, ch: C.PluginChange) => call<C.Plugin>("PATCH", `/plugins/${seg(id)}`, ch),
  platforms: () => call<C.Platforms>("GET", "/platforms"),
  harnesses: () => call<C.Harnesses>("GET", "/harnesses"),
  saveSettings: (name: string, b: C.SettingsSave) => call<C.SettingsSaved>("PUT", `/plugins/${seg(name)}/settings`, b),
  clientUpdates: () => call<C.ClientUpdates>("GET", "/client-updates"),
  saveClientUpdates: (value: C.UpdateSource[] | null, base: string) => call<{ base: string }>("PUT", "/client-updates", { value, base }),
  checkUpdates: () => call<{ rows: C.UpdateRow[] }>("POST", "/client-updates/check"),
  pluginLog: () => call<{ entries: C.PluginLogEntry[] }>("GET", "/plugins/log"),

  users: () => call<C.Users>("GET", "/users"),
  addUser: (u: C.NewUser) => call<{ name: string }>("POST", "/users", u),
  updateUser: (name: string, ch: C.UserChange) => call<void>("PATCH", `/users/${seg(name)}`, ch),
  changePassword: (name: string, password: string) => call<void>("PUT", `/users/${seg(name)}/password`, { password } satisfies C.SetPassword),
  deleteUser: (name: string) => call<void>("DELETE", `/users/${seg(name)}`),

  keys: () => call<C.Keys>("GET", "/keys"),
  addKey: (b: C.CreateKey) => call<C.NewKey>("POST", "/keys", b),
  setKeyUser: (name: string, user: string) => call<void>("PATCH", `/keys/${seg(name)}`, { user } satisfies C.MoveKey),
  deleteKey: (name: string) => call<void>("DELETE", `/keys/${seg(name)}`),

  config: () => call<C.ConfigStatus>("GET", "/config"),
  converters: () => call<C.Converters>("GET", "/converters"),
  compile: () => call<C.CompileStatus>("GET", "/compile"),

  version: () => call<C.SystemVersion>("GET", "/system/version"),
  checkVersion: (force = false) => call<C.VersionCheck>("GET", `/system/check-updates${force ? "?force=true" : ""}`),
  updateProgram: () => call<C.UpdateResult>("POST", "/system/update"),
  rollbackVersions: () => call<C.RollbackVersions>("GET", "/system/rollback-versions"),
  rollback: (version: string) => call<C.UpdateResult>("POST", "/system/rollback", { version }),
  restart: () => call<void>("POST", "/system/restart"),
}

/** 迁移时建的用户：以前的 key 都归它，等管理员分给各人。 */
export const unassignedUser = "unassigned"

/**
 * 一个号某个长度的窗口的用量：管整个号的那个；没有时取 Gemini 那一组的（Google 号按组分：组名带 Gemini 的，没有就第一组）。
 * 别的组不看（用户 11-29 定：Antigravity 号只显示 Gemini）。没看到过时是 undefined。
 * 例：Google 号 Gemini 组 5 小时 25%、Claude 组 5 小时 60% → 5 小时取 25%。
 */
export function usageOf(account: C.Account, minutes: number) {
  const own = account.usage.find((u) => !u.scope && u.window_minutes === minutes)
  if (own) return own
  const grouped = account.usage.filter((u) => u.scope && u.window_minutes > 0)
  const scope = grouped.find((u) => /gemini/i.test(u.scope))?.scope ?? grouped[0]?.scope
  return grouped.find((u) => u.scope === scope && u.window_minutes === minutes)
}
