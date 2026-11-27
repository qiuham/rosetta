// 设置项的对比（v5-detail）：长文本按行、列表按项、表格按行。node --test web/e2e/diff.test.mjs。scripts/check.sh 跑它。
import assert from "node:assert/strict"
import test from "node:test"

import { hunks, lineDiff, listDiff, tableDiff, tableRows } from "../src/components/options-form/diff.ts"

test("长文本按行：只改一句，删一行加一行，两头不动", () => {
  const a = "one\ntwo\nthree\nfour"
  const b = "one\nTWO\nthree\nfour"
  const d = lineDiff(a, b)
  assert.deepEqual(d.filter((l) => l.op !== "same").map((l) => `${l.op}:${l.text}`).sort(), ["add:TWO", "del:two"])
  assert.equal(d.filter((l) => l.op === "same").length, 3)
})

test("长文本：只留改动附近几行，别的折起来", () => {
  const a = Array.from({ length: 30 }, (_, i) => `l${i}`).join("\n")
  const b = a.replace("l15", "L15")
  const h = hunks(lineDiff(a, b), 2)
  assert.equal(h[0].hidden, 13)
  assert.equal(h[0].lines.length, 6)
  assert.equal(h[1].hidden, 12)
})

test("列表：加、删、挪位", () => {
  const d = listDiff(["a", "b", "c", "d", "x"], ["b", "c", "d", "a", "e"])
  assert.deepEqual(d.added, ["e"])
  assert.deepEqual(d.removed, ["x"])
  assert.deepEqual(d.moved, [{ item: "a", from: 1, to: 4 }])
})

test("表格：按键认行，改了哪一格", () => {
  const before = tableRows([{ status: 429, code: "", signal: "retry_after" }, { status: 401, code: "", signal: "credential_invalid" }], ["status", "code"])
  const after = tableRows([{ status: 429, code: "", signal: "cooldown" }, { status: 418, code: "", signal: "return" }], ["status", "code"])
  const d = tableDiff(before, after)
  assert.deepEqual(d.map((r) => `${r.op}:${r.key}`), ["change:429", "add:418", "del:401"])
  assert.deepEqual(d[0].cells, [{ col: "signal", before: "retry_after", after: "cooldown" }])
})
