// 复杂项的行（v5-detail）：默认行能改、能删、能挪，写回这一层只写不同的。node --test web/e2e/rows.test.mjs。scripts/check.sh 跑它。
import assert from "node:assert/strict"
import test from "node:test"

import { encodeList, encodeMap, encodeRows, move, slotsOfList, slotsOfMap, slotsOfPaste, slotsOfRows, slotState } from "../src/components/options-form/rows.ts"
import { mergeValue } from "../src/components/options-form/schema.ts"

const keys = ["status", "code"]
const errs = [
  { status: 401, code: "", signal: "credential_invalid", cooldown: 1800 },
  { status: 429, code: "", signal: "retry_after", cooldown: 0 },
  { status: 0, code: "TOS_VIOLATION", signal: "disable", cooldown: 0 },
]
const errSchema = { type: "array", "x-row-keys": keys, "x-row-delete": "delete" }

test("错误表：没改时不写", () => {
  const s = slotsOfRows(keys, "delete", errs, undefined)
  assert.equal(encodeRows(keys, "delete", errs, s), undefined)
})

test("错误表：改一行默认的处理方式，只写这一行", () => {
  const s = slotsOfRows(keys, "delete", errs, undefined)
  s[1] = { ...s[1], value: { ...s[1].value, signal: "cooldown", cooldown: 60 } }
  assert.deepEqual(encodeRows(keys, "delete", errs, s), [{ status: 429, code: "", signal: "cooldown", cooldown: 60 }])
})

test("错误表：删一行默认的写删除标记；合并后这一行没了", () => {
  const s = slotsOfRows(keys, "delete", errs, undefined)
  s[2] = { ...s[2], deleted: true }
  const own = encodeRows(keys, "delete", errs, s)
  assert.deepEqual(own, [{ code: "TOS_VIOLATION", delete: true }])
  assert.deepEqual(mergeValue(errSchema, errs, own), errs.slice(0, 2))
  // 读回来：这一行画成删掉的
  const back = slotsOfRows(keys, "delete", errs, own)
  assert.equal(back[2].deleted, true)
  assert.equal(back.length, 3)
})

test("错误表：改一行默认的状态码 = 删旧键、加新键；合并后 430 在、429 不在", () => {
  const s = slotsOfRows(keys, "delete", errs, undefined)
  s[1] = { ...s[1], value: { ...s[1].value, status: 430 } }
  const own = encodeRows(keys, "delete", errs, s)
  assert.deepEqual(own, [{ status: 429, delete: true }, { status: 430, code: "", signal: "retry_after", cooldown: 0 }])
  const eff = mergeValue(errSchema, errs, own)
  assert.deepEqual(eff.map((r) => r.status), [401, 0, 430])
})

test("错误表：撤销删除回到不写", () => {
  const s = slotsOfRows(keys, "delete", errs, [{ status: 401, delete: true }])
  assert.equal(s[0].deleted, true)
  s[0] = { ...s[0], deleted: false }
  assert.equal(encodeRows(keys, "delete", errs, s), undefined)
})

test("有先后的列表：挪位、删、加；挪回去就不写", () => {
  const base = ["Accept", "Authorization", "Content-Type"]
  let s = slotsOfList(base, undefined)
  s = move(s, 2, -1)
  assert.deepEqual(encodeList(base, s), ["Accept", "Content-Type", "Authorization"])
  assert.equal(slotState(s[1], base, true, 1), "changed")
  s = move(s, 1, 1)
  assert.equal(encodeList(base, s), undefined)
  s[0] = { ...s[0], deleted: true }
  s.push({ origin: null, value: "X-New", deleted: false })
  assert.deepEqual(encodeList(base, s), ["Authorization", "Content-Type", "X-New"])
  // 读回来：删掉的默认项放回原位
  const back = slotsOfList(base, ["Authorization", "Content-Type", "X-New"])
  assert.deepEqual(back.map((x) => [x.value, x.deleted]), [["Accept", true], ["Authorization", false], ["Content-Type", false], ["X-New", false]])
})

test("批量粘贴：默认里有的认回来，没粘的当删掉", () => {
  const base = ["a", "b", "c"]
  const s = slotsOfPaste(base, "c\n\n a \nd\n")
  assert.deepEqual(encodeList(base, s), ["c", "a", "d"])
  assert.equal(s.find((x) => x.value === "b").deleted, true)
})

test("映射：改值、删默认键（写 null）、改名、新加；合并后对", () => {
  const base = { "claude-*": "x", "gpt-*": "y" }
  const s = slotsOfMap(base, undefined)
  assert.equal(encodeMap(base, s), undefined)
  s[0] = { ...s[0], value: "x2" }
  s[1] = { ...s[1], key: "gpt-5*" }
  s.push({ origin: null, key: "o3", value: "z", deleted: false })
  s.push({ origin: null, key: "", value: "", deleted: false }) // 空行不写
  const own = encodeMap(base, s)
  assert.deepEqual(own, { "gpt-*": null, "claude-*": "x2", "gpt-5*": "y", o3: "z" })
  const schema = { type: "object", additionalProperties: { type: "string" } }
  assert.deepEqual(mergeValue(schema, base, own), { "claude-*": "x2", "gpt-5*": "y", o3: "z" })
  // 读回来：gpt-* 是删掉的
  const back = slotsOfMap(base, { "gpt-*": null })
  assert.equal(back[1].deleted, true)
})
