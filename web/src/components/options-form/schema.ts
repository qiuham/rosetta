/**
 * 选项表单用的小工具：JSON Schema 的类型（只用到 sdk/opt/schema.go 生成的那几种写法）、几层怎么合、
 * 一层里怎么只留和上一层不一样的、按组摊平。
 */

/** sdk/opt.Schema 生成的 JSON Schema（draft 2020-12）里表单用到的部分。x- 开头的是 rosetta 自己加的（写法见 schema.go）。 */
export type JSONSchema = {
  type?: "object" | "array" | "string" | "integer" | "number" | "boolean"
  properties?: Record<string, JSONSchema>
  additionalProperties?: boolean | JSONSchema
  items?: JSONSchema
  enum?: unknown[]
  default?: unknown
  /** 中文名：网页上显示它，不显示英文键名。 */
  title?: string
  description?: string
  placeholder?: string
  minimum?: number
  maximum?: number
  /** 放在哪一组（opt.Sections 的键）。结构写了就整个放进去；没写时它的字段各自按自己的组。 */
  "x-section"?: string
  /** 组内先后：数小的在前；没写的排在组的最后。 */
  "x-section-order"?: number
  /** 根上：组的先后和中文名。 */
  "x-sections"?: Array<{ key: string; title: string }>
  /** 结构字段的先后。 */
  "x-order"?: string[]
  /** 枚举值的中文，和 enum 一一对应。 */
  "x-enum-titles"?: string[]
  /** 数的单位，例“秒”。 */
  "x-unit"?: string
  /** 映射两列的中文名。 */
  "x-key-title"?: string
  "x-value-title"?: string
  /** 长文字：用多行框。 */
  "x-multiline"?: boolean
  /** 长文字，空着就用官方原文（原文在 接入详情 的 originals）：框里直接放原文（灰色），改了才写。 */
  "x-original"?: boolean
  /** 敏感值（例 client secret）：只显示后 4 位，点进去才显示全文、能改。 */
  "x-secret"?: boolean
  /** 有先后的字符串列表（例：请求头顺序）：编号行，上移下移、批量粘贴。 */
  "x-ordered"?: boolean
  /** 模型目录：映射的键是模型名。 */
  "x-catalog"?: boolean
  /** 按这几个键逐行合并的表（错误表）：每层只写改了的行。 */
  "x-row-keys"?: string[]
  /** 按行合并的表的删除标记字段（例 delete）：删上一层的行就写一行同键、这个字段为真的。 */
  "x-row-delete"?: string
  /** 一键加的行（错误表的“限流”“过载”“不可用”）。 */
  "x-presets"?: Array<{ title: string; row: Record<string, unknown> }>
}

/** 一层选项：选项名 → 值，只含这一层写了的项。 */
export type Layer = Record<string, unknown>

export const isMap = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v)

/** 结构（有 properties）的字段，按 x-order 排；x-order 里没有的排在后面。 */
export function ordered(s: JSONSchema): Array<[string, JSONSchema]> {
  const props = s.properties ?? {}
  const order = s["x-order"] ?? []
  const keys = [...order.filter((k) => k in props), ...Object.keys(props).filter((k) => !order.includes(k))]
  return keys.map((k) => [k, props[k]])
}

/** 表格一格的值：没写、空串、0 都算空（同后端：错误表的 status 0、code "" 是不限，cooldown 0 是用默认）。 */
const cell = (v: unknown) => (v === undefined || v === null || v === "" || v === 0 || v === false ? null : v)

/** 一行的键（x-row-keys 的那几个字段的值），用来认同一行。 */
export function rowKey(keys: string[], row: unknown) {
  const r = isMap(row) ? row : {}
  return JSON.stringify(keys.map((k) => cell(r[k])))
}

/** 两行一样吗（逐格比，空的算一样）。 */
export function sameRow(a: unknown, b: unknown) {
  const x = isMap(a) ? a : {}
  const y = isMap(b) ? b : {}
  return [...new Set([...Object.keys(x), ...Object.keys(y)])].every((k) => same(cell(x[k]), cell(y[k])))
}

/** 是不是删除标记的行（x-row-delete 那个字段为真）。 */
export const isDeleteRow = (del: string | undefined, r: unknown) => !!del && isMap(r) && r[del] === true

/**
 * 按行合并（同后端 errtab.Rows）：后一层的行代替前一层键相同的那一行，新键加在后面；删除标记（x-row-delete）删掉前一层同键的行。
 */
export function mergeRows(keys: string[], base: unknown[], top: unknown[], del?: string) {
  const out = [...base]
  for (const r of top) {
    const i = out.findIndex((x) => rowKey(keys, x) === rowKey(keys, r))
    if (isDeleteRow(del, r)) {
      if (i >= 0) out.splice(i, 1)
    } else if (i >= 0) out[i] = r
    else out.push(r)
  }
  return out
}

/**
 * 一项两层叠成生效的值（下层 top 盖上层 base），照后端加载选项的合法（opt.Load：YAML 解到上一层的值上）：
 * 结构按字段盖（里层同样）；映射按键盖，值写 null 是删掉这个键；按行合并的表（x-row-keys）逐行盖；标量、列表整个换。
 */
export function mergeValue(s: JSONSchema | undefined, base: unknown, top: unknown): unknown {
  if (top === undefined) return base
  if (s?.properties && isMap(top)) {
    const out: Layer = isMap(base) ? { ...base } : {}
    for (const [k, v] of Object.entries(top)) out[k] = mergeValue(s.properties[k], out[k], v)
    return out
  }
  if (isMap(s?.additionalProperties) && isMap(top)) {
    const out: Layer = isMap(base) ? { ...base } : {}
    for (const [k, v] of Object.entries(top)) {
      if (v === null) delete out[k]
      else out[k] = v
    }
    return out
  }
  if (s?.["x-row-keys"] && Array.isArray(top)) return mergeRows(s["x-row-keys"], Array.isArray(base) ? base : [], top, s["x-row-delete"])
  return top
}

/** 几层叠成生效的值（下层盖上层）。例：merge(s, 默认值, 平台设置) 是号的设置的上一层。 */
export function merge(schema: JSONSchema, ...layers: Array<Layer | null | undefined>): Layer {
  let out: unknown = {}
  for (const l of layers) if (l) out = mergeValue({ ...schema, type: "object" }, out, l)
  return out as Layer
}

/**
 * 官方原文填进空着的长文字（x-original 的项默认值是空串，原文在 接入详情 的 originals，和选项同形）：
 * v 里这些项是空串或没写时换成原文。例：fillOriginals({agy: {prompt_text: {system: ""}}}, {agy: {prompt_text: {system: "You are…"}}})
 * → {agy: {prompt_text: {system: "You are…"}}}。表单拿它当默认值：框里直接放原文（灰色），和原文一样的不写。
 */
export function fillOriginals(v: Layer, originals: Layer | undefined): Layer {
  if (!originals) return v
  const out: Layer = { ...v }
  for (const [k, o] of Object.entries(originals)) {
    if (isMap(o)) out[k] = fillOriginals(isMap(out[k]) ? (out[k] as Layer) : {}, o)
    else if (out[k] === undefined || out[k] === "") out[k] = o
  }
  return out
}

/** 两个值一样吗（按 JSON 比）。 */
export function same(a: unknown, b: unknown) {
  return JSON.stringify(a ?? null) === JSON.stringify(b ?? null)
}

/**
 * 这一层只留和上一层 parent 不一样的（保存时只写改过的）：结构、映射逐项比（映射删上一层没有的键的 null 不留）；
 * 按行合并的表只留改过的行（删除标记只留上一层有这一行的）；别的整个比。全一样时返回 undefined（不写）。
 * 例：own {errors: [{status: 429, code: "", signal: "cooldown"}（和默认一样）, {status: 418, signal: "return"}]} → 只留 418 那行。
 */
export function prune(s: JSONSchema | undefined, own: unknown, parent: unknown): unknown {
  if (own === undefined) return undefined
  if (s?.properties && isMap(own)) {
    const p = isMap(parent) ? parent : {}
    const out: Layer = {}
    for (const [k, v] of Object.entries(own)) {
      const x = prune(s.properties[k], v, p[k])
      if (x !== undefined) out[k] = x
    }
    return Object.keys(out).length ? out : undefined
  }
  if (isMap(s?.additionalProperties) && isMap(own)) {
    const p = isMap(parent) ? parent : {}
    const out = Object.fromEntries(Object.entries(own).filter(([k, v]) => (v === null ? k in p : !same(v, p[k]))))
    return Object.keys(out).length ? out : undefined
  }
  const keys = s?.["x-row-keys"]
  if (keys && Array.isArray(own)) {
    const p = Array.isArray(parent) ? parent : []
    const del = s?.["x-row-delete"]
    const out = own.filter((r) => isDeleteRow(del, r)
      ? p.some((x) => rowKey(keys, x) === rowKey(keys, r))
      : !p.some((x) => sameRow(x, r)))
    return out.length ? out : undefined
  }
  return same(own, parent) ? undefined : own
}

/** 一层整份只留和上一层不一样的。 */
export function pruneLayer(schema: JSONSchema, own: Layer, parent: Layer): Layer {
  return (prune({ ...schema, type: "object" }, own, parent) ?? {}) as Layer
}

/** 一项的值写成一行短文字（例：确认改动时的改前、改后）。 */
export function brief(v: unknown) {
  if (v === undefined || v === null || v === "") return "未设置"
  if (typeof v === "boolean") return v ? "开" : "关"
  if (Array.isArray(v)) return v.length === 0 ? "空" : v.every((x) => typeof x !== "object") ? v.join("、") : `${v.length} 项`
  if (isMap(v)) {
    const n = Object.keys(v).length
    return n === 0 ? "空" : `${n} 项`
  }
  return String(v)
}

/**
 * 表单怎么画这一项：开关、下拉、一行字、长文字、数、时长、字符串列表、有先后的列表、整数列表、多段文字、字符串映射、
 * 对象映射（模型目录）、按行合并的表、对象的列表（表格）、结构（里层再画一张表单）、别的（按 JSON 改）。
 */
export type Kind = "bool" | "enum" | "string" | "secret" | "original" | "text" | "number" | "duration" | "list" | "ordered" | "numbers" |
  "paragraphs" | "map" | "objmap" | "rows" | "table" | "object" | "json"

const scalar = (s: JSONSchema | undefined) => !!s && ["string", "integer", "number", "boolean"].includes(s.type ?? "")

export function kindOf(s: JSONSchema): Kind {
  if (s.enum) return "enum"
  switch (s.type) {
    case "boolean": return "bool"
    case "string": return s["x-original"] ? "original" : s["x-secret"] ? "secret" : s["x-multiline"] ? "text" : "string"
    case "integer":
    case "number": return s["x-unit"] === "秒" ? "duration" : "number"
    case "array": {
      const it = s.items
      if (it?.type === "string" && !it.enum) return s["x-multiline"] ? "paragraphs" : s["x-ordered"] ? "ordered" : "list"
      if (it?.type === "integer" && !it.enum) return "numbers"
      if (it?.type === "object" && it.properties && Object.values(it.properties).every(scalar)) return s["x-row-keys"] ? "rows" : "table"
      return "json"
    }
    case "object": {
      if (s.properties) return "object"
      const v = s.additionalProperties
      if (isMap(v) && (v.type === "string" || v.type === "number" || v.type === "integer") && !v.enum) return "map"
      if (isMap(v) && v.properties && Object.values(v.properties).every(scalar)) return "objmap"
      return "json"
    }
  }
  return "json"
}

/** 长文字、列表、表格这几种：旁边有“对比”按钮，diff 按行、按项、按行列显示。 */
export function diffShape(k: Kind): "text" | "list" | "table" | "value" {
  switch (k) {
    case "original":
    case "text":
    case "paragraphs": return "text"
    case "list":
    case "ordered":
    case "numbers": return "list"
    case "map":
    case "objmap":
    case "rows":
    case "table":
    case "object":
    case "json": return "table"
  }
  return "value"
}

/** 下拉的选项：值和中文；默认的那一项后面标“（默认）”。 */
export function enumItems(s: JSONSchema, parent: unknown) {
  const titles = s["x-enum-titles"] ?? []
  return (s.enum ?? []).map((e, i) => {
    const label = titles[i] ?? (e === "" ? "未设置" : String(e))
    return { value: String(e), label, isDefault: e === parent }
  })
}

/** 模型映射一行的键写法：* 只能写在最后、只写一个（同后端 llm.Common.Validate）。 */
export function checkModelKey(k: string) {
  const stars = k.split("*").length - 1
  return stars > 1 || (stars === 1 && !k.endsWith("*")) ? "* 只能放在末尾，且只能一个" : ""
}

/** 秒写成人看的时长：90 → “1.5 分钟”，3600 → “1 小时”。 */
export function durationText(sec: number) {
  if (sec >= 3600 && sec % 360 === 0) return `${sec / 3600} 小时`
  if (sec >= 60 && sec % 6 === 0) return `${sec / 60} 分钟`
  return `${sec} 秒`
}

// ───────────── 按组摊平 ─────────────

/** 设置页的一项：path 是从顶层到它的键（例 ["claude_code", "header_order"]），section 是组。 */
export type Item = { path: string[]; key: string; schema: JSONSchema; section: string; order: number; title: string }

/** 组：键和中文名。没有 x-sections 时用这份（同 sdk/opt.Sections）。 */
export const defaultSections = [
  { key: "connection", title: "连接" }, { key: "model", title: "模型" }, { key: "header", title: "请求头" }, { key: "identity", title: "身份" },
  { key: "body", title: "请求体" }, { key: "prompt", title: "系统提示" }, { key: "error", title: "错误处理" }, { key: "auth", title: "登录与刷新" },
  { key: "quota", title: "额度" }, { key: "other", title: "其他" },
]

/**
 * 把 schema 摊成设置项：写了 x-section 的（叶子或整个结构）是一项；没写的结构往里找；没写的叶子放进“其他”。
 * 组内按 x-section-order 排，一样的照摊开的先后。例：Anthropic 的 claude_code.header_order 在“请求头”。
 */
export function flatten(schema: JSONSchema): Item[] {
  const out: Item[] = []
  const walk = (s: JSONSchema, prefix: string[]) => {
    for (const [k, p] of ordered(s)) {
      const path = [...prefix, k]
      if (!p["x-section"] && p.properties) {
        walk(p, path)
        continue
      }
      out.push({ path, key: path.join("."), schema: p, section: p["x-section"] ?? "other", order: p["x-section-order"] ?? 1e6, title: p.title ?? k })
    }
  }
  walk(schema, [])
  return out.map((it, i) => ({ it, i })).sort((a, b) => a.it.order - b.it.order || a.i - b.i).map((x) => x.it)
}

/** 值 v 里路径 path 的那一项。 */
export function getAt(v: unknown, path: string[]): unknown {
  let cur = v
  for (const k of path) {
    if (!isMap(cur)) return undefined
    cur = cur[k]
  }
  return cur
}

/** 把一层 v 里路径 path 的那一项换成 x（undefined 是删掉；空了的结构一起删）。返回新的一层。 */
export function setAt(v: Layer, path: string[], x: unknown): Layer {
  const [k, ...rest] = path
  const out: Layer = { ...v }
  const next = rest.length ? setAt(isMap(out[k]) ? (out[k] as Layer) : {}, rest, x) : x
  if (next === undefined || (rest.length && isMap(next) && Object.keys(next).length === 0)) delete out[k]
  else out[k] = next
  return out
}

/** 设置项是否匹配搜索词：中文名、配置键（含路径）。 */
export function matches(it: Item, q: string) {
  const s = q.trim().toLowerCase()
  if (!s) return true
  return it.title.toLowerCase().includes(s) || it.key.toLowerCase().includes(s)
}
