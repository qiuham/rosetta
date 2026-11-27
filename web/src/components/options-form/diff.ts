/**
 * 设置项的对比（v5-detail，用户 11-27）：长文本按行、列表按项（加、删、挪位）、表格按行（新增、删除、改了哪一格）、单个值改前改后。
 * “对比官方”按钮和保存确认框用同一套。纯函数，node --test 测（web/e2e/diff.test.mjs）。
 */

/** 按行对比的一行：same 没改，del 删掉的（红），add 加上的（绿）。a、b 是改前、改后的行号（从 1 起）。 */
export type Line = { op: "same" | "del" | "add"; text: string; a?: number; b?: number }

/** 两段文字按行对比（最长公共子序列）。 */
export function lineDiff(before: string, after: string): Line[] {
  const a = before === "" ? [] : before.split("\n")
  const b = after === "" ? [] : after.split("\n")
  // 两头相同的行先去掉，中间再做 LCS（长原文只改一句时快）。
  let head = 0
  while (head < a.length && head < b.length && a[head] === b[head]) head++
  let tail = 0
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++
  const x = a.slice(head, a.length - tail)
  const y = b.slice(head, b.length - tail)
  const n = x.length
  const m = y.length
  const dp: number[][] = Array.from({ length: n + 1 }, () => new Array<number>(m + 1).fill(0))
  for (let i = n - 1; i >= 0; i--) for (let j = m - 1; j >= 0; j--) dp[i][j] = x[i] === y[j] ? dp[i + 1][j + 1] + 1 : Math.max(dp[i + 1][j], dp[i][j + 1])
  const out: Line[] = []
  for (let i = 0; i < head; i++) out.push({ op: "same", text: a[i], a: i + 1, b: i + 1 })
  let i = 0
  let j = 0
  while (i < n || j < m) {
    if (i < n && j < m && x[i] === y[j]) {
      out.push({ op: "same", text: x[i], a: head + i + 1, b: head + j + 1 })
      i++
      j++
    } else if (j < m && (i >= n || dp[i][j + 1] >= dp[i + 1][j])) {
      out.push({ op: "add", text: y[j], b: head + j + 1 })
      j++
    } else {
      out.push({ op: "del", text: x[i], a: head + i + 1 })
      i++
    }
  }
  for (let k = 0; k < tail; k++) out.push({ op: "same", text: a[a.length - tail + k], a: a.length - tail + k + 1, b: b.length - tail + k + 1 })
  return out
}

/** 一段：改动附近的行；hidden 是这一段前面省掉的没改的行数。 */
export type Hunk = { hidden: number; lines: Line[] }

/** 只留改动附近 context 行，别的折起来（hidden 记行数）。全文没改时返回空。 */
export function hunks(lines: Line[], context = 3): Hunk[] {
  const keep = lines.map(() => false)
  lines.forEach((l, i) => {
    if (l.op === "same") return
    for (let k = Math.max(0, i - context); k <= Math.min(lines.length - 1, i + context); k++) keep[k] = true
  })
  const out: Hunk[] = []
  let hidden = 0
  let cur: Hunk | null = null
  lines.forEach((l, i) => {
    if (!keep[i]) {
      hidden++
      cur = null
      return
    }
    if (!cur) {
      cur = { hidden, lines: [] }
      out.push(cur)
      hidden = 0
    }
    cur.lines.push(l)
  })
  if (out.length && hidden) out.push({ hidden, lines: [] })
  return out
}

/** 列表对比：加了哪几项、删了哪几项、哪几项挪了位置（从第几挪到第几，从 1 起）。 */
export type ListDiff = { added: string[]; removed: string[]; moved: Array<{ item: string; from: number; to: number }> }

const text = (v: unknown) => (typeof v === "string" ? v : JSON.stringify(v))

export function listDiff(before: unknown[], after: unknown[]): ListDiff {
  const a = before.map(text)
  const b = after.map(text)
  const added = b.filter((x) => !a.includes(x))
  const removed = a.filter((x) => !b.includes(x))
  // 挪位：两边都有的项，去掉加删以后相对先后变了的。按最长公共子序列找不动的，剩下的算挪了。
  const ca = a.filter((x) => b.includes(x))
  const cb = b.filter((x) => a.includes(x))
  const stay = new Set(lineDiff(ca.join("\n"), cb.join("\n")).filter((l) => l.op === "same").map((l) => l.text))
  const moved = cb.filter((x) => !stay.has(x)).map((x) => ({ item: x, from: a.indexOf(x) + 1, to: b.indexOf(x) + 1 }))
  return { added, removed, moved }
}

/** 表格对比的一行：新增、删掉、改了（cells 是改了的格：列名、改前、改后）。 */
export type RowChange =
  | { op: "add"; key: string; row: Record<string, unknown> }
  | { op: "del"; key: string; row: Record<string, unknown> }
  | { op: "change"; key: string; cells: Array<{ col: string; before: unknown; after: unknown }> }

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v)
const empty = (v: unknown) => v === undefined || v === null || v === "" || v === 0 || v === false

/**
 * 表格按行对比。行用 keyOf 认（映射的键、错误表的状态码 + 错误码、请求头的名称）；一行是对象时逐格比，是单个值时整格比（列名 value）。
 */
export function tableDiff(before: Array<[string, unknown]>, after: Array<[string, unknown]>): RowChange[] {
  const out: RowChange[] = []
  const bm = new Map(before)
  const am = new Map(after)
  const asRow = (v: unknown) => (isObj(v) ? v : { value: v })
  for (const [k, v] of after) {
    if (!bm.has(k)) {
      out.push({ op: "add", key: k, row: asRow(v) })
      continue
    }
    const x = asRow(bm.get(k))
    const y = asRow(v)
    const cells = [...new Set([...Object.keys(x), ...Object.keys(y)])]
      .filter((c) => !(empty(x[c]) && empty(y[c])) && JSON.stringify(x[c] ?? null) !== JSON.stringify(y[c] ?? null))
      .map((c) => ({ col: c, before: x[c], after: y[c] }))
    if (cells.length) out.push({ op: "change", key: k, cells })
  }
  for (const [k, v] of before) if (!am.has(k)) out.push({ op: "del", key: k, row: asRow(v) })
  return out
}

/** 把映射、行的列表摊成表格对比的行：映射按键；行按 keys 那几格（没有时按第一列，再没有按位置）。 */
export function tableRows(v: unknown, keys?: string[]): Array<[string, unknown]> {
  if (isObj(v)) return Object.entries(v)
  if (!Array.isArray(v)) return []
  const seen = new Map<string, number>()
  return v.map((r, i) => {
    let k = String(i + 1)
    if (isObj(r)) {
      const ks = keys ?? Object.keys(r).slice(0, 1)
      const parts = ks.map((c) => (empty(r[c]) ? "" : String(r[c])))
      if (parts.some(Boolean)) k = parts.filter(Boolean).join(" ")
    }
    const n = seen.get(k) ?? 0
    seen.set(k, n + 1)
    return [n ? `${k} (${n + 1})` : k, r] as [string, unknown]
  })
}
