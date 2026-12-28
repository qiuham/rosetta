// 时间短写法的单元测试（v4-cards）：node --test web/e2e/format.test.mjs（Node 24 直接读 .ts）。scripts/check.sh 跑它。
import assert from "node:assert/strict"
import test from "node:test"

import { formatDuration, formatLeft, formatSpan, formatTPS } from "../src/lib/format.ts"

const S = 1000, M = 60 * S, H = 60 * M, D = 24 * H
const now = Date.parse("2026-11-27T10:00:00+08:00")
const at = (ms) => new Date(now + ms).toISOString()

test("formatSpan：最多两段，第二段是 0 不写", () => {
  assert.equal(formatSpan(2 * D + 13 * H), "2d13h")
  assert.equal(formatSpan(2 * D + 13 * H + 59 * M), "2d13h")
  assert.equal(formatSpan(2 * D), "2d")
  assert.equal(formatSpan(5 * H + 12 * M), "5h12m")
  assert.equal(formatSpan(5 * H), "5h")
  assert.equal(formatSpan(45 * M), "45m")
  assert.equal(formatSpan(M + 5 * S), "1m5s")
  assert.equal(formatSpan(30 * S), "30s")
  assert.equal(formatSpan(400), "0s")
})

test("formatLeft：倒计时到分，不到 1 分钟写秒，过去的返回 null", () => {
  assert.equal(formatLeft(at(2 * D + 13 * H + 20 * M), now), "2d13h")
  assert.equal(formatLeft(at(5 * H + 12 * M + 40 * S), now), "5h12m")
  assert.equal(formatLeft(at(45 * M + 59 * S), now), "45m")
  assert.equal(formatLeft(at(30 * S), now), "30s")
  assert.equal(formatLeft(at(-5 * M), now), null)
  assert.equal(formatLeft(at(0), now), null)
  assert.equal(formatLeft(null, now), null)
})

test("formatDuration：耗时", () => {
  assert.equal(formatDuration(350), "350ms")
  assert.equal(formatDuration(1234), "1.2s")
  assert.equal(formatDuration(65 * S), "1m5s")
})

test("formatTPS：输出速度", () => {
  assert.equal(formatTPS(null), "—")
  assert.equal(formatTPS(undefined), "—")
  assert.equal(formatTPS(0), "0.0 tok/s")
  assert.equal(formatTPS(42.36), "42.4 tok/s")
  assert.equal(formatTPS(420.6), "421 tok/s")
})

test("windowName：额度窗口写短写法（5h、7d），单位同 formatSpan", async () => {
  const { windowName } = await import("../src/lib/format.ts")
  assert.equal(windowName(300), "5h")
  assert.equal(windowName(10080), "7d")
  assert.equal(windowName(60), "1h")
  assert.equal(windowName(1440), "1d")
  assert.equal(windowName(43200), "30d")
  assert.equal(windowName(90), "1h30m")
})

test("formatCount：K、M、B，三位有效数字内一位小数（照 CPA formatCompactNumber）", async () => {
  const { formatCount } = await import("../src/lib/format.ts")
  assert.equal(formatCount(999), "999")
  assert.equal(formatCount(1000), "1K")
  assert.equal(formatCount(1284), "1.3K")
  assert.equal(formatCount(72_000), "72K")
  assert.equal(formatCount(123_456), "123K")
  assert.equal(formatCount(999_999), "1M")
  assert.equal(formatCount(1_700_000), "1.7M")
  assert.equal(formatCount(2.5e9), "2.5B")
})
