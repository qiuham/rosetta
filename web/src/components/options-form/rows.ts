/**
 * 复杂项（列表、表格、映射）编辑时的行（v5-detail，用户 11-27：默认行完全开放，能改、能删、能挪）。
 * 每一行记着它是从默认的哪一行来的（origin），删掉的默认行留着（deleted，画成删除线、能撤销）。
 * 保存时按种类把行写回这一层要存的值：
 *   - 整个换的列表、表格（例：请求头顺序、请求头）：和默认一样就不写，不一样就写整份。
 *   - 按行合并的表（错误表，x-row-keys）：只写改了、加了的行；删掉的默认行写删除标记（x-row-delete）。
 *   - 映射（模型映射、模型目录）：只写改了、加了的键；删掉的默认键写 null。
 * 纯函数，node --test 测（web/e2e/rows.test.mjs）。
 */
import { isMap, rowKey, same, sameRow } from "./schema.ts"

/** 一行：value 是这一行现在的值；origin 是它在默认值里的位置（新加的是 null）；deleted 是删掉的默认行。 */
export type Slot<T> = { origin: number | null; value: T; deleted: boolean }

/** 一行算空吗：空串、没写、所有格都空的对象。空行不写进设置（例：刚点“添加”还没填的行）。 */
export function emptyValue(v: unknown): boolean {
  if (v === undefined || v === null || v === "") return true
  if (isMap(v)) return Object.values(v).every((x) => x === undefined || x === null || x === "" || x === 0 || x === false)
  return false
}

/** 留下的行（没删、不空）的值。 */
export function liveOf<T>(slots: Slot<T>[]): T[] {
  return slots.filter((s) => !s.deleted && !emptyValue(s.value)).map((s) => s.value)
}

/**
 * 整个换的列表、表格的行：own 没写时就是默认的行；写了时按值认出哪几行来自默认，默认里没认到的行当作删掉的（放回它在默认里的位置）。
 * 例：parent [A, B, C]，own [A, C, D] → A（来自 0）、B（删掉，来自 1）、C（来自 2）、D（新加）。
 */
export function slotsOfList<T>(parent: T[], own: T[] | undefined): Slot<T>[] {
  if (own === undefined) return parent.map((value, i) => ({ origin: i, value, deleted: false }))
  const used = new Set<number>()
  const out: Slot<T>[] = own.map((value) => {
    let i = parent.findIndex((p, j) => !used.has(j) && same(p, value))
    if (i < 0) i = -1
    else used.add(i)
    return { origin: i >= 0 ? i : null, value, deleted: false }
  })
  parent.forEach((value, i) => {
    if (used.has(i)) return
    const at = out.findIndex((s) => s.origin !== null && s.origin > i)
    out.splice(at < 0 ? out.length : at, 0, { origin: i, value, deleted: true })
  })
  return out
}

/** 整个换的列表写回：和默认一样不写（undefined），不一样写整份。 */
export function encodeList<T>(parent: T[], slots: Slot<T>[]): T[] | undefined {
  const v = liveOf(slots)
  return same(v, parent) ? undefined : v
}

type Row = Record<string, unknown>

/** 一行删除标记：认行的几格加上删除标记字段。例：{status: 401, delete: true}。 */
function deleteMark(keys: string[], del: string, r: Row): Row {
  const out: Row = {}
  for (const k of keys) if (!emptyValue(r[k]) && r[k] !== 0) out[k] = r[k]
  out[del] = true
  return out
}

/**
 * 按行合并的表（错误表）的行：默认的每一行，这一层改了就是改后的，写了删除标记就是删掉的；这一层新加的键放在后面。
 */
export function slotsOfRows(keys: string[], del: string | undefined, parent: Row[], own: Row[] | undefined): Slot<Row>[] {
  const mine = own ?? []
  const isDel = (r: Row) => !!del && r[del] === true
  const out: Slot<Row>[] = parent.map((p, i) => {
    const o = mine.find((r) => rowKey(keys, r) === rowKey(keys, p))
    if (o && isDel(o)) return { origin: i, value: p, deleted: true }
    return { origin: i, value: o ?? p, deleted: false }
  })
  for (const r of mine) {
    if (isDel(r) || parent.some((p) => rowKey(keys, p) === rowKey(keys, r))) continue
    out.push({ origin: null, value: r, deleted: false })
  }
  return out
}

/**
 * 按行合并的表写回：默认里有、现在没有这组键的行写删除标记；现在的行和默认里同键的行不一样（或默认里没有）就写。
 * 改了一行的键（例：429 改成 430）就是删掉 429、加上 430。全一样时 undefined。
 */
export function encodeRows(keys: string[], del: string | undefined, parent: Row[], slots: Slot<Row>[]): Row[] | undefined {
  const live = liveOf(slots)
  const out: Row[] = []
  if (del) {
    for (const p of parent) if (!live.some((r) => rowKey(keys, r) === rowKey(keys, p))) out.push(deleteMark(keys, del, p))
  }
  for (const r of live) {
    const base = parent.find((p) => rowKey(keys, p) === rowKey(keys, r))
    if (!base || !sameRow(base, r)) out.push(r)
  }
  return out.length ? out : undefined
}

/** 映射的一行：key 是现在的键（能改），origin 是它在默认里的键（新加的是 null）。 */
export type MapSlot = { origin: string | null; key: string; value: unknown; deleted: boolean }

/** 映射的行：默认的键（这一层写了 null 的是删掉的、写了值的是改后的），加上这一层新加的键。 */
export function slotsOfMap(parent: Record<string, unknown>, own: Record<string, unknown> | undefined): MapSlot[] {
  const mine = own ?? {}
  const out: MapSlot[] = Object.entries(parent).map(([k, v]) => {
    if (k in mine && mine[k] === null) return { origin: k, key: k, value: v, deleted: true }
    return { origin: k, key: k, value: k in mine ? mine[k] : v, deleted: false }
  })
  for (const [k, v] of Object.entries(mine)) if (!(k in parent) && v !== null) out.push({ origin: null, key: k, value: v, deleted: false })
  return out
}

/**
 * 映射写回：默认里有、现在没有的键写 null；现在的键和默认不一样（或默认里没有）就写。键空的行、值还没填的新行不算；
 * 同一个键写了几行时后面的算。
 * 例：默认 {a: 1, b: 2}，现在 b 改名成 c → {b: null, c: 2}。全一样时 undefined。
 */
export function encodeMap(parent: Record<string, unknown>, slots: MapSlot[]): Record<string, unknown> | undefined {
  const live = new Map<string, unknown>()
  for (const s of slots) if (!s.deleted && s.key.trim() && !(s.origin === null && emptyValue(s.value))) live.set(s.key.trim(), s.value)
  const out: Record<string, unknown> = {}
  for (const k of Object.keys(parent)) if (!live.has(k)) out[k] = null
  for (const [k, v] of live) if (!(k in parent) || !same(v, parent[k])) out[k] = v
  return Object.keys(out).length ? out : undefined
}

/** 一行和默认比的样子：default 没改（灰色），changed 改了，added 新加的，deleted 删掉的默认行（删除线）。 */
export type SlotState = "default" | "changed" | "added" | "deleted"

/** 列表、表格的一行的样子。at 是它在留下的行里的位置：有先后的（ordered）挪了位置也算改了。 */
export function slotState<T>(s: Slot<T>, parent: T[], ordered = false, at = -1): SlotState {
  if (s.deleted) return "deleted"
  if (s.origin === null) return "added"
  if (!same(s.value, parent[s.origin])) return "changed"
  return ordered && at !== s.origin ? "changed" : "default"
}

/** 按行合并的表的一行：格子空的算一样（同 sameRow）。 */
export function rowState(s: Slot<Row>, parent: Row[]): SlotState {
  if (s.deleted) return "deleted"
  if (s.origin === null) return "added"
  return sameRow(s.value, parent[s.origin]) ? "default" : "changed"
}

/** 映射的一行。 */
export function mapState(s: MapSlot, parent: Record<string, unknown>): SlotState {
  if (s.deleted) return "deleted"
  if (s.origin === null) return "added"
  return s.key === s.origin && same(s.value, parent[s.origin]) ? "default" : "changed"
}

/** 把第 i 行和它上（d=-1）、下（d=1）一行对换。 */
export function move<T>(list: T[], i: number, d: -1 | 1): T[] {
  const j = i + d
  if (j < 0 || j >= list.length) return list
  const out = [...list]
  ;[out[i], out[j]] = [out[j], out[i]]
  return out
}

/** 批量粘贴的文字换成有先后的列表的行：一行一项；默认里有的认回来，默认里有、粘贴里没有的当作删掉。 */
export function slotsOfPaste(parent: string[], text: string): Slot<string>[] {
  const lines = text.split("\n").map((x) => x.trim()).filter(Boolean)
  return slotsOfList(parent, lines)
}
