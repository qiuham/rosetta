/**
 * 接入类型的模拟：每个平台、客户端的选项说明（转换器的 Schema 和默认值），rosetta.yaml 里每个类型的设置
 * （platforms.<平台>、clients.<客户端>，第 2 层）和保存（检查、差异、文件 sha256）。
 * Schema 照 sdk/opt.Schema 的写法，只留主要选项；值不合 Schema、不认识的键照后端回 400。
 */
import type * as C from "@/api/contract"

import { accounts, accountSettings, clientDefs, configState, modelsOf, platformDefs, type MockAccount } from "@/mocks/data"
import { matches } from "@/mocks/glob"

type Schema = Record<string, unknown>
type Val = Record<string, unknown>

/** 一个转换器（同 C.Converter，Schema 和默认值typed 一点）。 */
/** 一个转换器（同 C.Converter）。 */
export type MockConverter = C.Converter

// ───────────── Schema 的小工具 ─────────────

const at = (section: string, order: number): Schema => ({ "x-section": section, "x-section-order": order })
const str = (title: string, x: Schema = {}): Schema => ({ type: "string", title, ...x })
const list = (title: string, x: Schema = {}): Schema => ({ type: "array", title, items: { type: "string" }, ...x })
const map = (title: string, key: string, value: string, item: Schema = { type: "string" }, x: Schema = {}): Schema =>
  ({ type: "object", title, additionalProperties: item, "x-key-title": key, "x-value-title": value, ...x })
const obj = (title: string, properties: Record<string, Schema>, x: Schema = {}): Schema => ({ type: "object", title, properties, "x-order": Object.keys(properties), ...x })
/** 每个字段的 default 是第 1 层默认值（sdk/opt.Schema 这么写）。 */
const withDefaults = (schema: Schema, defaults: Val): Schema => {
  const props = (schema.properties ?? {}) as Record<string, Schema>
  const out: Record<string, Schema> = {}
  for (const [k, p] of Object.entries(props)) {
    const v = defaults[k]
    out[k] = v === undefined ? p : { ...p, default: p.type === "object" && p.properties ? undefined : v }
  }
  return { ...schema, properties: out }
}

/** 分组（同 sdk/opt.Sections）。 */
const sections = [
  { key: "connection", title: "连接" }, { key: "model", title: "模型" }, { key: "header", title: "请求头" }, { key: "identity", title: "身份" },
  { key: "body", title: "请求体" }, { key: "prompt", title: "系统提示" }, { key: "error", title: "错误处理" }, { key: "quota", title: "额度" },
  { key: "other", title: "其他" },
]

const signal = str("处理方式", { enum: ["retry_other", "cooldown", "retry_after", "return", "disable"], "x-enum-titles": ["换号", "冷却", "稍后重试", "返回错误", "停用账号"] })
const errorRow: Schema = {
  type: "object", properties: {
    status: { type: "integer", title: "状态码", description: "留空则不限制" }, code: str("错误码", { description: "留空则不限制" }), signal,
    cooldown: { type: "integer", title: "冷却时长", description: "留空则使用默认值", minimum: 0, "x-unit": "秒" },
    delete: { type: "boolean", title: "删除" },
  },
}
const headerRow: Schema = { type: "object", properties: { name: str("名称"), value: str("值"), delete: { type: "boolean", title: "删除" } } }

/** 上游转换器都有的选项（llm.Common 加 opt.Base）。 */
function commonSchema(extra: Record<string, Schema>): Schema {
  const properties: Record<string, Schema> = {
    models: list("模型白名单", { description: "留空按账号清单，支持 * 通配", ...at("model", 10) }),
    model_map: map("模型映射", "请求模型", "实际模型", { type: "string" }, { description: "* 只能放在末尾", ...at("model", 20) }),
    exclude_models: list("排除模型", { description: "支持 * 通配", ...at("model", 30) }),
    params: map("默认参数", "参数", "值", { type: "number" }, { description: "客户端未设置时使用", ...at("body", 10) }),
    system_prompt: {
      type: "object", title: "系统提示", description: "修改客户端的系统提示", properties: {
        prepend: list("前置内容", { description: "添加到最前，每项一段", "x-multiline": true, ...at("prompt", 10) }),
        replace: str("替换内容", { description: "填写后替换整段", "x-multiline": true, "x-original": true, default: "", ...at("prompt", 12) }),
        remove: {
          type: "array", title: "删除内容", description: "删除匹配的部分", ...at("prompt", 14),
          items: { type: "object", properties: { unit: str("匹配单位", { enum: ["", "line", "sentence"], "x-enum-titles": ["整段", "按行", "按句"] }), exact: str("整段相同"), prefix: str("开头是") } },
        },
      },
    },
    errors: {
      type: "array", title: "错误处理", ...at("error", 10), items: errorRow, "x-row-keys": ["status", "code"], "x-row-delete": "delete",
      "x-presets": [{ title: "限流", row: { status: 429, signal: "cooldown" } }, { title: "过载", row: { status: 529, signal: "retry_other" } }],
    },
    disable_messages: list("停用关键词", { description: "错误含此句时停用账号", ...at("error", 20) }),
    headers: { type: "array", title: "请求头", description: "添加、修改或删除请求头", items: headerRow, ...at("header", 10) },
    replace_headers: { type: "boolean", title: "不发送官方头", description: "仅发送上方的请求头", ...at("header", 12) },
    pass_headers: list("透传请求头", { description: "原样转发客户端的这些头", ...at("header", 14) }),
    tls: obj("TLS 档案", { min_version: str("最低版本", { enum: ["tls1.2", "tls1.3"], "x-enum-titles": ["TLS 1.2", "TLS 1.3"] }), cipher_suites: list("加密套件", { "x-ordered": true }) },
      { description: "按官方客户端握手", ...at("connection", 80) }),
    plans: map("套餐名称", "套餐编号", "显示名", { type: "string" }, at("quota", 40)),
    ...extra,
  }
  return { type: "object", properties, "x-order": Object.keys(properties), "x-sections": sections }
}

/** 客户端转换器的选项（llm.ClientCommon）。 */
const clientSchema: Schema = {
  type: "object", "x-order": ["paths", "key_from", "models_paths"],
  "x-sections": [{ key: "connection", title: "连接" }, { key: "model", title: "模型" }],
  properties: {
    paths: list("地址", { description: "例 POST /v1/responses", "x-ordered": true, ...at("connection", 10) }),
    key_from: {
      type: "array", title: "密钥位置", description: "读 rosetta 密钥的位置，按先后找", ...at("connection", 20),
      items: { type: "object", properties: {
        header: str("请求头", { description: "例 X-Api-Key" }), scheme: str("前缀", { description: "例 Bearer；空是整个头" }), query: str("查询参数", { description: "例 key" }),
      } },
    },
    models_paths: list("模型列表地址", { description: "例 GET /v1/models", "x-ordered": true, ...at("model", 10) }),
  },
}

// ───────────── 转换器 ─────────────

/** 平台设置里宿主的键（config.HostSettings）：地址、数 token、关闭冷却。客户端没有。 */
export const hostSchema: Schema = {
  type: "object", "x-order": ["base_url", "base_url_claude", "base_url_chat", "base_url_responses", "base_url_antigravity", "count_tokens", "disable_cooling"], "x-sections": sections,
  properties: {
    base_url: str("地址", { description: "账号未填地址时使用", ...at("connection", 10) }),
    base_url_claude: str("Messages 地址", { description: "账号未填地址时使用", ...at("connection", 11) }),
    base_url_chat: str("Chat Completions 地址", { description: "账号未填地址时使用", ...at("connection", 12) }),
    base_url_responses: str("Responses 地址", { description: "账号未填地址时使用", ...at("connection", 13) }),
    base_url_antigravity: str("Antigravity 地址", { description: "账号未填地址时使用", ...at("connection", 14) }),
    count_tokens: str("Token 计数方式", { enum: ["local", "upstream"], "x-enum-titles": ["本地估算", "转发"], default: "local", ...at("other", 10) }),
    disable_cooling: { type: "boolean", title: "关闭冷却", description: "失败后照常换号或重试，但不记冷却", default: false, ...at("error", 30) },
  },
}

const commonDefaults: Val = { errors: [{ status: 401, signal: "retry_other" }, { status: 429, signal: "cooldown" }, { status: 529, signal: "retry_other" }], tls: { min_version: "tls1.2" } }
/** 模拟的官方系统提示原文（resources/ 下的资源，表单“载入原文”用）。 */
const officialPrompt = "You are Claude Code, Anthropic's official CLI for Claude."

function upstream(name: string, platform: string, auth: C.AuthKind, format: string, extra: Record<string, Schema>, defaults: Val, originals?: Val): MockConverter {
  return { name, platform, client: "", auth, format, schema: withDefaults(commonSchema(extra), defaults), defaults, ...(originals ? { originals } : {}) }
}

/** Google 的模型目录（agy.models）：模型名 → agy 里的值。只有它标了 x-catalog，所以只有 Google 有“新模型”。 */
const googleCatalog: Val = Object.fromEntries([["gemini-3-pro", "Gemini 3 Pro", 65536, "HIGH"], ["gemini-3-flash", "Gemini 3 Flash", 65536, ""],
  ["gemini-4-neon-high", "Gemini 4 Neon", 32768, "HIGH"], ["claude-sonnet-5-5-high", "Claude Sonnet 5.5", 64000, "MEDIUM"], ["claude-opus-5-5-high", "Claude Opus 5.5", 32000, "HIGH"]]
  .map(([slug, title, max, level]) => [slug, { enum: title, name: title, max_output_tokens: max, thinking_level: level }]))

const version = (client_version: string, x: Val = {}): Val => ({ client_version, ...x })

/** 客户端的第 1 层默认值（official.yaml）：照内置的三个。 */
function clientDefaults(name: string): Val {
  const first = name === "claude_code" ? "X-Api-Key" : "Authorization"
  return {
    paths: [...clientDefs.find((x) => x.name === name)!.paths],
    key_from: [{ header: first }, { header: first === "X-Api-Key" ? "Authorization" : "X-Api-Key", scheme: "Bearer" }],
    models_paths: name === "claude_code" ? ["GET /v1/models"] : ["GET /v1/models", "GET /models"],
  }
}

export const converters: MockConverter[] = [
  upstream("anthropic-key", "anthropic", "apikey", "claude", {}, { ...commonDefaults, plans: { claude_pro: "Pro" } }),
  upstream("anthropic-sub", "anthropic", "oauth", "claude",
    { client_version: str("客户端版本", { description: "用于 User-Agent", ...at("identity", 10) }),
      claude_code: obj("Claude Code", { synth_headers: map("合成请求头", "头名", "值"), header_order: list("请求头顺序", { "x-ordered": true }) }, { description: "按官方客户端组装", ...at("header", 30) }) },
    version("2.1.358", { ...commonDefaults, claude_code: { synth_headers: { "X-App": "cli" }, header_order: ["Accept", "Content-Type", "X-Api-Key"] },
      plans: { claude_max_5x: "Max 5x", claude_max_20x: "Max 20x", claude_team_6_25x: "Team 6.25x" }, disable_messages: ["This organization has been disabled"] }),
    { system_prompt: { replace: officialPrompt } }),
  upstream("codex", "openai", "oauth", "responses",
    { client_version: str("客户端版本", { description: "用于 User-Agent", ...at("identity", 10) }),
      transport: str("发送方式", { description: "自动则按地址选择", enum: ["auto", "websocket", "http"], "x-enum-titles": ["自动", "WebSocket", "HTTP"], ...at("connection", 30) }),
      ws_fallback_cooldown: { type: "integer", title: "长连接回退冷却", description: "临时改走 HTTP 的秒数", "x-unit": "秒", ...at("connection", 34) },
      originator: str("来源标识", { description: "originator 头", ...at("identity", 30) }),
      platform: str("平台", { description: "User-Agent 括号里的值", ...at("identity", 20) }), terminal: str("终端", { description: "User-Agent 里的终端", ...at("identity", 22) }),
      beta_features: str("测试功能", { description: "测试功能头的值", ...at("body", 20) }) },
    version("0.180.0", { ...commonDefaults, transport: "auto", ws_fallback_cooldown: 300, originator: "codex_cli_rs", platform: "Ubuntu 22.4.0; x86_64", terminal: "xterm-256color",
      beta_features: "", plans: { chatgpt_plusplan: "Plus", chatgpt_proplan: "Pro", chatgpt_teamplan: "Team" } }),
    { system_prompt: { replace: "You are Codex, based on GPT-5. You are running as a coding agent in the Codex CLI on a user's computer." } }),
  upstream("antigravity", "google", "oauth", "antigravity",
    { agy: obj("agy", {
      client_version: str("客户端版本", { description: "用于 User-Agent", ...at("identity", 10) }),
      user_agent: str("User-Agent", { description: "可用 {version}", ...at("identity", 28) }),
      header_order: list("请求头顺序", { description: "按此顺序发送请求头", "x-ordered": true, ...at("header", 30) }),
      models: map("模型目录", "模型名", "agy 值", { type: "object", "x-order": ["enum", "name", "max_output_tokens", "thinking_level"], properties: {
        enum: str("枚举名"), name: str("显示名"), max_output_tokens: { type: "integer", title: "最大输出", description: "0 表示不设置", minimum: 0 },
        thinking_level: str("思考档位", { description: "留空则不设置", enum: ["", "MINIMAL", "LOW", "MEDIUM", "HIGH", "XHIGH"] }),
      } }, { description: "模型名对应的 agy 值", "x-catalog": true, ...at("model", 40) }),
    }, { description: "按官方 agy 组装", ...at("identity", 20) }) },
    version("1.5.18", { ...commonDefaults, agy: { client_version: "1.5.18", user_agent: "antigravity/1.5.18 windows/x64", header_order: ["Content-Type", "Authorization"], models: googleCatalog },
      plans: { google_ultra: "Ultra", google_pro: "Pro", google_ai_pro: "AI Pro" } }),
    { system_prompt: { replace: "You are Antigravity, an AI coding agent built by Google." } }),
  ...(["chat", "claude", "responses"] as const).map((format) => upstream(`deepseek-${format}`, "deepseek", "apikey", format,
    { balance: obj("余额查询", {
      path: str("路径"), field: str("余额字段"), currency_field: str("币种字段"), currency: str("币种"),
      warn_below: { type: "number", title: "偏低线", description: "低于它标黄" }, low_below: { type: "number", title: "不足线", description: "低于它标红" },
      every: { type: "integer", title: "查询间隔", "x-unit": "秒" },
    }, at("quota", 30)) },
    { ...commonDefaults, balance: { path: "/user/balance", field: "balance_infos.0.total_balance", currency_field: "balance_infos.0.currency", currency: "CNY", warn_below: 10, low_below: 0.5, every: 600 } })),
  ...clientDefs.map((c): MockConverter => ({
    name: c.name, platform: "", client: c.name, auth: "", format: c.format,
    schema: withDefaults(clientSchema, clientDefaults(c.name)), defaults: clientDefaults(c.name),
  })),
]

const platformSettings = new Map<string, Val | null>()

// ───────────── 类型的设置 ─────────────

const keyOf = (kind: C.TypeKind, name: string) => `${kind}/${name}`

/** rosetta.yaml 里这个类型的设置（没写是 null）。 */
export function typeSettings(kind: C.TypeKind, name: string): Val | null {
  return platformSettings.get(keyOf(kind, name)) ?? null
}

/** 第 1 层默认值里路径 path 的值（所有转换器的默认值合起来，第一个有它的算）。 */
function defaultAt(platform: string, path: string): unknown {
  for (const c of converters) if (c.platform === platform && c.defaults[path] !== undefined) return c.defaults[path]
  return undefined
}

/** 设置里路径 path 的值（没有时 undefined）。 */
const dig = (v: unknown, path: string[]): unknown => path.reduce<unknown>((x, k) => (x && typeof x === "object" && !Array.isArray(x) ? (x as Val)[k] : undefined), v)

/** 嵌套对象按键盖（映射按键合、列表整个换），返回新对象。 */
function overlay(base: Val, top: Val): Val {
  const out: Val = { ...base }
  for (const [k, v] of Object.entries(top)) {
    const b = out[k]
    out[k] = v && typeof v === "object" && !Array.isArray(v) && b && typeof b === "object" && !Array.isArray(b) ? overlay(b as Val, v as Val) : v
  }
  return out
}

/**
 * 一个号生效的选项（路由模拟用）：转换器默认值 → 平台设置 → 号的设置。只管路由要的几项（模型白名单、模型映射）。
 */
export function optionsOf(a: MockAccount): Val {
  const cs = converters.filter((c) => c.platform === a.platform)
  let out: Val = {}
  for (const c of cs) out = overlay(out, c.defaults)
  const s = platformSettings.get(keyOf("platform", a.platform))
  if (s) out = overlay(out, s)
  const text = accountSettings.get(a.id)?.options
  if (text?.trim()) {
    try {
      const own: unknown = JSON.parse(text)
      if (own && typeof own === "object" && !Array.isArray(own)) out = overlay(out, own as Val)
    } catch {
      // 写坏的号的设置不生效（同后端加载不了）
    }
  }
  return out
}

/** 模型映射：先找精确项，没有再找最长的 * 前缀项。没有时 undefined。 */
function resolveIn(m: unknown, model: string): string | undefined {
  if (!m || typeof m !== "object") return undefined
  const mm = m as Record<string, string>
  if (mm[model]) return mm[model]
  let best: string | undefined
  for (const [k, v] of Object.entries(mm)) {
    if (k.endsWith("*") && model.startsWith(k.slice(0, -1)) && (!best || k.length > best.length)) best = v
  }
  return best
}

/** 客户端发的模型名在号 a 上换成什么上游模型名；不换时就是原名。 */
export function upstreamModelOf(a: MockAccount, model: string): string {
  const o = optionsOf(a)
  return resolveIn(o.model_map, model) ?? model
}

/** 号 a 接不接这个模型：平台写了模型白名单就只看它，否则看号的清单。 */
export function acceptsModel(a: MockAccount, model: string): boolean {
  const o = optionsOf(a)
  const name = upstreamModelOf(a, model)
  const white = o.models as string[] | undefined
  if (Array.isArray(white) && white.length) return white.some((p) => matches(p, name))
  return modelsOf(a).includes(name)
}

// ───────────── GET /types、GET /types/{kind}/{name} ─────────────

/** 模拟的官方客户端版本：选项 client_version 现在的值（设置写了用设置的，否则转换器默认值里的第一个）。 */
export function clientVersion(platform: string): string {
  const s = platformSettings.get(keyOf("platform", platform))
  const own = s?.client_version
  if (typeof own === "string" && own) return own
  return (defaultAt(platform, "client_version") as string | undefined) ?? ""
}

/** 平台的新模型：各号清单里有、模型目录里没有的模型名。没有模型目录的平台是 null。 */
export function newModels(platform: string): string[] | null {
  const known = new Set<string>()
  let has = false
  for (const c of converters) {
    if (c.platform !== platform) continue
    const d = c.defaults.agy as Val | undefined
    const s = dig(platformSettings.get(keyOf("platform", platform)), ["agy", "models"])
    for (const m of [d?.models, s]) if (m && typeof m === "object") { has = true; for (const k of Object.keys(m)) known.add(k) }
  }
  if (!has) return null
  const out = new Set<string>()
  for (const a of accounts) if (a.platform === platform) for (const m of modelsOf(a)) if (!known.has(m)) out.add(m)
  return [...out].sort()
}

/** GET /types 的一项。 */
export function typeItem(kind: C.TypeKind, name: string): C.TypeItem | null {
  const convs = converters.filter((c) => (kind === "client" ? c.client === name : c.platform === name))
  if (kind === "platform") {
    const p = platformDefs.find((x) => x.name === name)
    if (!p) return null
    const own = accounts.filter((a) => a.platform === name)
    return {
      kind, name, title: p.title, icon: "", icon_dark: "", color: p.color, formats: [...p.formats], auths: [...p.auths], base_urls: { ...p.base_urls },
      presets: structuredClone(p.presets ?? []),
      simulates: p.simulates, usage_scope: p.usage_scope, paths: [], converters: convs.map((c) => c.name), client_version: clientVersion(name), accounts: own.length,
      models: new Set(own.flatMap(modelsOf)).size, new_models: newModels(name),
    }
  }
  const cl = clientDefs.find((x) => x.name === name)
  if (!cl) return null
  return {
    kind, name, title: cl.title, icon: "", icon_dark: "", color: cl.color, formats: [cl.format], auths: [], base_urls: {}, presets: [], simulates: "",
    paths: clientPaths(name), converters: convs.map((c) => c.name), client_version: "", accounts: 0, models: 0, new_models: null,
  }
}

export function typeItems(): C.TypeItem[] {
  return [...platformDefs.map((p) => typeItem("platform", p.name)!), ...clientDefs.map((c) => typeItem("client", c.name)!)]
}

/** 客户端现在接的地址：设置里的先后，没写用默认值。 */
export function clientPaths(name: string): string[] {
  const own = platformSettings.get(keyOf("client", name))?.paths
  return Array.isArray(own) && own.length ? (own as string[]) : (clientDefaults(name).paths as string[])
}

/** GET /types/{kind}/{name}。类型没有时 null。 */
export function typeDetail(kind: string, name: string): C.TypeDetail | null {
  if (kind !== "platform" && kind !== "client") return null
  const type = typeItem(kind, name)
  if (!type) return null
  return {
    type, converters: converters.filter((c) => (kind === "client" ? c.client === name : c.platform === name)) as C.Converter[],
    host_schema: kind === "platform" ? hostSchema : { type: "object", properties: {} },
    settings: { value: structuredClone(platformSettings.get(keyOf(kind, name)) ?? null), base: configState.hash },
  }
}

// ───────────── PUT /types/{kind}/{name}/settings ─────────────

/** 一个平台或客户端的全部选项 Schema 合成一张（宿主的键在前）：键 → Schema。 */
function flatSchema(kind: C.TypeKind, name: string): Record<string, Schema> {
  const out: Record<string, Schema> = {}
  for (const s of [kind === "platform" ? hostSchema : {}, ...converters.filter((c) => (kind === "client" ? c.client === name : c.platform === name)).map((c) => c.schema)]) {
    for (const [k, v] of Object.entries((s.properties ?? {}) as Record<string, Schema>)) out[k] = { ...out[k], ...v, properties: { ...(out[k]?.properties ?? {}), ...(v.properties ?? {}) } }
  }
  return out
}

/** 值和 Schema 对不对。对时 null，不对时说给人听的原因（where 是这一项在 rosetta.yaml 里的位置）。 */
function checkValue(s: Schema | undefined, v: unknown, where: string): string | null {
  if (v === null) return null // 映射里写 null 是删掉这个键
  if (s?.enum && Array.isArray(s.enum) && !s.enum.includes(v)) return `${where} 要写 ${s.enum.join("、") || ""}，不能写 ${JSON.stringify(v)}`
  switch (s?.type) {
    case "string": return typeof v === "string" ? null : `${where} 要写字符串`
    case "integer": return Number.isInteger(v) ? null : `${where} 要写整数`
    case "number": return typeof v === "number" ? null : `${where} 要写数字`
    case "boolean": return typeof v === "boolean" ? null : `${where} 要写 true 或 false`
    case "array":
      if (!Array.isArray(v)) return `${where} 要写成列表`
      for (let i = 0; i < v.length; i++) {
        if (s.items && v[i] !== null) {
          const err = checkValue(s.items as Schema, v[i], `${where}[${i}]`)
          if (err) return err
        }
      }
      return null
    case "object": {
      if (typeof v !== "object" || Array.isArray(v)) return `${where} 要写成映射（键: 值）`
      const props = s.properties as Record<string, Schema> | undefined
      const more = s.additionalProperties as Schema | boolean | undefined
      for (const [k, e] of Object.entries(v as Val)) {
        const sub = props?.[k] ?? (more && typeof more === "object" ? more : undefined)
        if (!sub) return `${where} 里不认识的键 ${k}`
        const err = checkValue(sub, e, `${where} 的 ${k}`)
        if (err) return err
      }
      return null
    }
    default: return null
  }
}

/**
 * 保存设置（同后端 config.SetSettings 加 Loader.Try）：先检查写法，再算差异；confirm 为真、有改动时写入并换文件的 sha256。
 * base 和文件现在的 sha256 不一样回 409。返回状态码和正文（出错时是 ErrorBody）。
 */
export function saveSettings(kind: string, name: string, b: C.SettingsSave): { status: number; body: C.SettingsSaved | C.ErrorBody } {
  if (kind !== "platform" && kind !== "client") return { status: 404, body: { error: `接入类型 ${kind}/${name} 不存在` } }
  const item = typeItem(kind, name)
  if (!item) return { status: 404, body: { error: `接入类型 ${kind}/${name} 不存在` } }
  if (b.base !== configState.hash) return { status: 409, body: { error: "rosetta.yaml 在你打开以后又被改过：刷新后再改" } }
  const where = `${kind === "platform" ? "platforms" : "clients"} 里 ${name}`
  const value = b.settings
  if (value !== null && (typeof value !== "object" || Array.isArray(value))) return { status: 400, body: { error: `${where} 的设置要写成映射（键: 值）` } }
  if (value) {
    const schema = flatSchema(kind, name)
    for (const [k, v] of Object.entries(value)) {
      const err = !schema[k] ? `${kind === "platform" ? "platforms" : "clients"} 里不认识的键 ${k}` : checkValue(schema[k], v, `${where} 的 ${k}`)
      if (err) return { status: 400, body: { error: err } }
    }
    // 客户端的地址：要写成“方法 路径”，模型列表只能是 GET，不能在 /api/ 下，几个客户端之间不能重复。
    if (kind === "client") {
      for (const [field, s] of [["paths", /^[A-Z]+ \/./], ["models_paths", /^GET \/./]] as const) {
        for (const p of (value[field] as string[] | undefined) ?? []) {
          if (!s.test(p)) return { status: 400, body: { error: `${where} 的 ${field}：地址 "${p}" 要写成“方法 路径”，例 ${field === "paths" ? "POST" : "GET"} /v1/xxx` } }
          if (p.includes(" /api/")) return { status: 400, body: { error: `${where} 的 ${field}：地址 "${p}" 不能在 /api/ 下` } }
          const other = clientDefs.find((c) => c.name !== name && clientPaths(c.name).includes(p))
          if (other) return { status: 400, body: { error: `${where} 的 ${field}：地址 "${p}" 和 clients.${other.name} 的重复` } }
        }
      }
      for (const [i, k] of (value.key_from as Val[] | undefined ?? []).entries()) {
        if (Boolean(k.header) === Boolean(k.query)) return { status: 400, body: { error: `${where} 的 key_from[${i}]：请求头和查询参数只能写一个` } }
      }
    }
  }
  const before = typeSettings(kind, name)
  const same = JSON.stringify(before ?? {}) === JSON.stringify(value ?? {})
  const after = same ? before : value
  const result: C.SettingsSaved = {
    diff: same ? "" : textDiff(toYaml(before), toYaml(after)), before: toYaml(before), after: toYaml(after),
    written: Boolean(b.confirm && !same), base: configState.hash,
  }
  if (result.written) {
    platformSettings.set(keyOf(kind, name), structuredClone(value))
    configState.version++
    configState.loadedAt = Date.now()
    configState.hash = nextHash()
    result.base = configState.hash
  }
  return { status: 200, body: result }
}

/** 模拟写文件后的新 sha256：64 位十六进制，每次写入都不一样。 */
function nextHash(): string {
  let out = ""
  for (let lane = 0; lane < 8; lane++) {
    let h = (0x811c9dc5 ^ Math.imul(lane + 1, 0x9e3779b9)) >>> 0
    for (const ch of `${lane}:${Math.random()}`) h = Math.imul(h ^ ch.charCodeAt(0), 0x01000193) >>> 0
    out += h.toString(16).padStart(8, "0")
  }
  return out
}

// ───────────── YAML 文本和差异 ─────────────

/** 把设置的值写成 YAML（同 rosetta.yaml 里那一段，键顶格）。没写、是空映射时是空串。 */
export function toYaml(v: Val | null): string {
  if (!v || !Object.keys(v).length) return ""
  return Object.entries(v).map(([k, x]) => scalar(k) + block(x, 2)).join("")
}

/** 键后面接的值：标量接在冒号后面，映射、列表另起一行缩进。 */
function block(x: unknown, indent: number): string {
  const pad = " ".repeat(indent)
  if (x === null || typeof x !== "object") return ` ${scalar(x)}\n`
  if (Array.isArray(x)) return x.length ? `\n${x.map((e) => `${pad}- ${inline(e, indent + 2)}`).join("")}` : ` []\n`
  const keys = Object.keys(x as Val)
  return keys.length ? `\n${Object.entries(x as Val).map(([k, e]) => `${pad}${scalar(k)}${block(e, indent + 2)}`).join("")}` : ` {}\n`
}

/** 列表的一项：映射的键和横线写在同一行。 */
function inline(x: unknown, indent: number): string {
  if (x && typeof x === "object" && !Array.isArray(x)) {
    const es = Object.entries(x as Val)
    return es.map(([k, e], i) => `${i ? " ".repeat(indent) : ""}${scalar(k)}${block(e, indent + 2)}`).join("")
  }
  return `${scalar(x)}\n`
}

/** 标量的 YAML 写法：简单的直接写，其余加双引号。 */
function scalar(x: unknown): string {
  if (x === null || x === undefined) return "null"
  if (typeof x !== "string") return String(x)
  return /^[A-Za-z0-9_][A-Za-z0-9_ ./:@-]*$/.test(x) && !/^(true|false|null|yes|no|on|off|~|-?\d+(\.\d+)?)$/.test(x) ? x : JSON.stringify(x)
}

/** 两段文本的逐行差异（同 config.TextDiff）：每行前面“ ”“-”“+”，只留改动前后 context 行，“…”是省掉的没改的行；没改动是空串。 */
export function textDiff(a: string, b: string, context = 3): string {
  const xs = a ? a.split("\n") : [], ys = b ? b.split("\n") : []
  const n = xs.length, m = ys.length
  // 最长公共子序列（段都不长，直接动态规划）
  const len = Array.from({ length: n + 1 }, () => new Uint16Array(m + 1))
  for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--) len[i][j] = xs[i] === ys[j] ? len[i + 1][j + 1] + 1 : Math.max(len[i + 1][j], len[i][j + 1])
  const ops: Array<[op: " " | "-" | "+", text: string]> = []
  for (let i = 0, j = 0; i < n || j < m;) {
    if (i < n && j < m && xs[i] === ys[j]) { ops.push([" ", xs[i]]); i++; j++ }
    else if (j >= m || (i < n && len[i + 1][j] >= len[i][j + 1])) { ops.push(["-", xs[i]]); i++ }
    else { ops.push(["+", ys[j]]); j++ }
  }
  if (!ops.some(([op]) => op !== " ")) return ""
  const keep = new Array<boolean>(ops.length).fill(false)
  ops.forEach(([op], i) => { if (op !== " ") for (let k = Math.max(0, i - context); k <= Math.min(ops.length - 1, i + context); k++) keep[k] = true })
  let out = "", gap = false
  ops.forEach(([op, text], i) => {
    if (!keep[i]) { gap = true; return }
    if (gap && out) out += "…\n"
    gap = false
    out += op + text + "\n"
  })
  return out
}

// 一开始 rosetta.yaml 里写了几个类型的设置：接入设置页一打开就有和默认不同的项（能“重置”）、保存有差异可看。
platformSettings.set(keyOf("platform", "openai"), { model_map: { "gpt-6.1": "gpt-6.1-sol" }, transport: "websocket" })
platformSettings.set(keyOf("platform", "anthropic"), { count_tokens: "upstream", model_map: { "claude-opus-4-6": "claude-opus-4-5" } })
platformSettings.set(keyOf("platform", "deepseek"), { errors: [{ status: 402, signal: "disable", cooldown: 0 }] })
platformSettings.set(keyOf("client", "codex_cli"), { models_paths: ["GET /v1/models"] })
