// 额度条颜色、订阅快到期、余额标色和写法的单元测试（v4-billing）：node --test web/e2e/billing.test.mjs。scripts/check.sh 跑它。
import assert from "node:assert/strict"
import test from "node:test"

import { balanceLevel, formatMoney, subscriptionSoon, usageLevel } from "../src/lib/billing.ts"

test("额度条四档：50% 起黄，80% 起红，100% 深红", () => {
  for (const [p, want] of [[0, "ok"], [49.9, "ok"], [50, "half"], [79.9, "half"], [80, "high"], [99.9, "high"], [100, "full"], [130, "full"]]) {
    assert.equal(usageLevel(p), want, `${p}%`)
  }
})

test("订阅快到期：剩不到 7 天标黄，7 天多不标，过期了不算快到期", () => {
  const H = 3_600_000, D = 24 * H
  const now = Date.parse("2026-11-27T10:00:00+08:00")
  const at = (ms) => new Date(now + ms).toISOString()
  assert.equal(subscriptionSoon(at(2 * D + 13 * H), now), true)
  assert.equal(subscriptionSoon(at(6 * D + 23 * H), now), true)
  assert.equal(subscriptionSoon(at(7 * D), now), true)
  assert.equal(subscriptionSoon(at(7 * D + H), now), false)
  assert.equal(subscriptionSoon(at(-H), now), false)
})

test("余额三档：低于 low_below 不足，低于 warn_below 偏低；界线 0 不看", () => {
  const q = { warn_below: 10, low_below: 0.5 }
  assert.equal(balanceLevel(236.8, q), "ok")
  assert.equal(balanceLevel(10, q), "ok")
  assert.equal(balanceLevel(6.42, q), "warn")
  assert.equal(balanceLevel(0.31, q), "low")
  assert.equal(balanceLevel(-2, q), "low")
  assert.equal(balanceLevel(-2, { warn_below: 0, low_below: 0 }), "ok")
})

test("余额写法：人民币 ¥、美元 $，别的写代码；100 以上不写小数", () => {
  assert.equal(formatMoney(23.5, "CNY"), "¥ 23.50")
  assert.equal(formatMoney(4.123, "USD"), "$ 4.12")
  assert.equal(formatMoney(236.8, "CNY"), "¥ 237")
  assert.equal(formatMoney(3, "EUR"), "EUR 3.00")
  assert.equal(formatMoney(3, ""), "3.00")
})
