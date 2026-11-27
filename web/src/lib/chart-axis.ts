/** Rough width of one tick character at the chart's 12px font. */
const charWidthPx = 7
const paddingPx = 8
const minWidthPx = 24

/** Short count label: 7, 980, 1.2k, 25k, 1.5M. */
export function formatCount(value: number) {
  const abs = Math.abs(value)
  const compact = (scaled: number, unit: string) => `${Number(scaled.toFixed(1))}${unit}`
  if (abs >= 1_000_000) return compact(value / 1_000_000, "M")
  if (abs >= 1_000) return compact(value / 1_000, "k")
  return String(Math.round(value))
}

/**
 * Y axis width in pixels that fits every tick label for counts up to `max`.
 * Under 1000 the labels are plain digits, and a nice tick can add one digit
 * (95 → 100). From 1000 the labels are compact, at most 4 characters ("7.5k").
 * From 500 the top tick can already pass 1000 (1200 → "1.2k").
 */
export function countAxisWidth(max: number) {
  const safe = Number.isFinite(max) && max > 0 ? max : 0
  const chars = safe >= 500 ? 4 : Math.min(3, String(Math.ceil(safe)).length + 1)
  return Math.max(minWidthPx, paddingPx + chars * charWidthPx)
}

/** Largest value of the given keys over all rows. */
export function maxOf<T>(rows: readonly T[], keys: readonly (keyof T)[]) {
  let max = 0
  for (const row of rows) {
    for (const key of keys) {
      const value = Number(row[key])
      if (Number.isFinite(value) && value > max) max = value
    }
  }
  return max
}
