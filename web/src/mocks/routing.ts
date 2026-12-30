/**
 * 模型路由的模拟：规则在内存里（一开始有六条，覆盖加权、分阶段、兜底、停用、被遮挡几种情况）。
 * 增删改、重排的检查同后端（store.RoutingRule.Normalize 加管理接口对目标的检查）；模拟照 app.SimulateRouting 的口径：
 * 按先后找第一条匹配的启用规则，列出候选账号（按阶段、目标、名字排）、各自可不可用和原因，再给“首选”。
 * 模拟只读状态：不改轮转的位置，也不占并发。
 */
import type * as C from "@/api/contract"

import { accounts, clientDefs, platformDefs, stamp, type MockAccount } from "@/mocks/data"
import { glob, matches } from "@/mocks/glob"
import { acceptsModel, upstreamModelOf } from "@/mocks/types"

/** 全局默认（rosetta.yaml 顶层的 strategy、rebind_on，config.DefaultStrategy、DefaultRebindOn）。规则的空串表示用它们。 */
export const GLOBAL = { strategy: "round_robin" as C.RoutingStrategy, rebind_on: "quota" as C.RebindOn, max_concurrency: 20 }

type Rule = Omit<C.RoutingRule, "shadowed_by">

const stage = (...targets: C.RoutingTarget[]): C.RoutingStage => ({ targets })
const t = (type: C.RoutingTargetType, target_id: string, weight = 1): C.RoutingTarget => ({ type, target_id, weight })

const seededAt = Date.now() - 3 * 24 * 3600_000
const seed = (id: number, b: C.RoutingRuleInput): Rule => ({ ...b, id, position: id, updated_at: stamp(seededAt - id * 3600_000), note: b.note })

let rules: Rule[] = [
  seed(1, { pattern: "gpt-6.1", enabled: true, stages: [stage(t("account", "cx05")), stage(t("platform", "openai"))], strategy: "fill_first", rebind_on: "",
    on_exhausted: "stop", note: "别名 gpt-6.1 先走 cx05" }),
  seed(2, { pattern: "gpt-*", enabled: true, stages: [stage(t("platform", "openai", 3), t("account", "cx01", 1))], strategy: "weighted_round_robin", rebind_on: "",
    on_exhausted: "fallback_all", note: "加权轮转：平台 3 份、cx01 1 份" }),
  seed(3, { pattern: "claude-*", enabled: true, stages: [stage(t("platform", "anthropic")), stage(t("platform", "google"))], strategy: "fill_first", rebind_on: "any",
    on_exhausted: "stop", note: "先 Anthropic，用不了再用 Google" }),
  seed(4, { pattern: "claude-sonnet-*", enabled: true, stages: [stage(t("account", "cl02"))], strategy: "", rebind_on: "", on_exhausted: "stop", note: "被上面的 claude-* 完全挡住" }),
  seed(5, { pattern: "deepseek-*", enabled: false, stages: [stage(t("platform", "deepseek"))], strategy: "", rebind_on: "", on_exhausted: "stop", note: "备用，平时停用" }),
  seed(6, { pattern: "gemini-*", enabled: true, stages: [stage(t("account", "ag02")), stage(t("platform", "google"))], strategy: "round_robin", rebind_on: "never",
    on_exhausted: "fallback_all", note: "" }),
]
let nextID = 7

const byPosition = () => [...rules].sort((a, b) => a.position - b.position || a.id - b.id)

/** 完全遮挡 pattern 的最早启用规则（同 admin.shadowedBy）：精确名用规则的 glob 语义比；通配模式只在确定完全包含时才算。 */
function shadowedBy(above: readonly Rule[], pattern: string): number {
  for (const r of above) {
    if (!r.enabled) continue
    if (!/[*?[\\]/.test(pattern)) {
      if (matches(r.pattern, pattern)) return r.id
      continue
    }
    if (!r.pattern.endsWith("*")) continue
    const prefix = r.pattern.slice(0, -1)
    if (!/[*?[\\]/.test(prefix) && pattern.startsWith(prefix) && !/[/[\\]/.test(pattern.slice(prefix.length))) return r.id
  }
  return 0
}

export function listRules(): C.RoutingRules {
  const sorted = byPosition()
  return {
    rules: sorted.map((r, i) => ({
      ...r, stages: r.stages.map((s) => ({ targets: s.targets.map((x) => ({ ...x })) })), position: i + 1,
      shadowed_by: shadowedBy(sorted.slice(0, i), r.pattern),
    })),
  }
}

// ───────────── 增删改、重排 ─────────────

type Reply = { status: number; body: C.RoutingRules | C.ErrorBody }
const bad = (error: string): Reply => ({ status: 400, body: { error } })

const oneOf = (what: string, v: string, allowed: string[]) => (allowed.includes(v) ? "" : `${what} "${v}" 不认识，只能是 ${allowed.join("、")}`)

/** 正文换成规则并查写法（同 routingRuleBody.rule 加 RoutingRule.Normalize）；不对时说原因。 */
function ruleFrom(b: C.RoutingRuleInput): { rule?: Rule; error?: string } {
  if (!b || typeof b !== "object") return { error: "正文要是 JSON：{\"pattern\", \"enabled\", \"stages\", …}" }
  const pattern = b.pattern?.trim() ?? ""
  if (!pattern) return { error: "路由规则要写模型匹配模式" }
  if (!glob(pattern)) return { error: `模型匹配模式 "${pattern}" 写错了：syntax error in pattern` }
  const strategy = b.strategy ?? "", rebind = b.rebind_on ?? ""
  const onExhausted = b.on_exhausted || "stop"
  const check = (strategy ? oneOf("选择策略", strategy, ["fill_first", "round_robin", "weighted_round_robin"]) : "")
    || (rebind ? oneOf("会话改绑", rebind, ["any", "quota", "never"]) : "")
    || oneOf("耗尽处理", onExhausted, ["stop", "fallback_all"])
  if (check) return { error: check }
  const stagesIn = b.stages ?? []
  if (!stagesIn.length) return { error: "路由规则至少要有一个阶段" }
  const stages: C.RoutingStage[] = []
  for (const [i, s] of stagesIn.entries()) {
    const n = `第 ${i + 1} 阶段`, targetsIn = s?.targets ?? []
    if (!targetsIn.length) return { error: `${n}：至少要有一个目标` }
    const targets: C.RoutingTarget[] = []
    for (const x of targetsIn) {
      const weight = x.weight ?? 1
      if (x.type !== "platform" && x.type !== "account") return { error: `${n}：目标类型 "${x.type}" 不认识，只能是 platform、account` }
      const target_id = x.target_id.trim()
      if (!target_id) return { error: `${n}：目标要写平台或账号` }
      if (!Number.isInteger(weight) || weight <= 0) return { error: `${n}：目标 ${target_id} 的权重要是正整数，不能是 ${x.weight}` }
      if (targets.some((y) => y.type === x.type && y.target_id === target_id)) return { error: `${n}：目标 ${target_id} 重复` }
      targets.push({ type: x.type, target_id, weight })
    }
    stages.push({ targets })
  }
  return { rule: { pattern, enabled: b.enabled ?? false, stages, strategy, rebind_on: rebind, on_exhausted: onExhausted, note: (b.note ?? "").trim(), id: 0, position: 0, updated_at: null } }
}

/** 目标都在：平台要编进本程序，账号要在库里（同 checkTargets）。 */
function checkTargets(r: Rule): string {
  for (const s of r.stages) for (const x of s.targets) {
    if (x.type === "platform" ? !platformDefs.some((p) => p.name === x.target_id) : !accounts.some((a) => a.id === x.target_id)) return `${x.type === "platform" ? "平台" : "账号"} ${x.target_id} 不存在`
  }
  return ""
}

/** 新增（id 为 0，排最后）或改写一条规则（先后不变）。成功回全部规则。 */
export function saveRule(id: number, b: C.RoutingRuleInput): Reply {
  const { rule, error } = ruleFrom(b)
  if (!rule) return bad(error!)
  if (rule.enabled && checkTargets(rule)) return bad(checkTargets(rule))
  if (rules.some((r) => r.id !== id && r.pattern === rule.pattern)) return { status: 409, body: { error: `保存路由规则 失败：模型匹配模式 ${rule.pattern} 的路由规则已存在` } }
  const now = Date.now()
  if (id === 0) rules.push({ ...rule, id: nextID++, position: rules.reduce((m, r) => Math.max(m, r.position) + 1, 1), updated_at: stamp(now) })
  else {
    const i = rules.findIndex((r) => r.id === id)
    if (i < 0) return { status: 404, body: { error: "路由规则不存在" } }
    rules[i] = { ...rule, id, position: rules[i].position, updated_at: stamp(now) }
  }
  return { status: 200, body: listRules() }
}

export function deleteRule(id: number): Reply {
  const i = rules.findIndex((r) => r.id === id)
  if (i < 0) return { status: 404, body: { error: "路由规则不存在" } }
  rules.splice(i, 1)
  return { status: 200, body: listRules() }
}

/** 重排：ids 要写全部规则的编号，按新的先后。缺了、重复、不存在都是 409（多半是别人刚增删过规则）。 */
export function reorderRules(ids: unknown): Reply {
  const list = Array.isArray(ids) ? ids : []
  const map = new Map(rules.map((r) => [r.id, r]))
  const ok = list.length === rules.length && new Set(list).size === list.length && list.every((id) => map.has(Number(id)))
  if (!ok) return { status: 409, body: { error: "规则已变化，请刷新后重试" } }
  rules = list.map((id, i) => ({ ...map.get(Number(id))!, position: i + 1 }))
  return { status: 200, body: listRules() }
}

// ───────────── 模拟 ─────────────

/** 在快照里的号：启用着的和人工暂停的（停用了、被上游停用的不在，模拟里不出现）。 */
const inSnapshot = (a: MockAccount) => a.enabled || a.paused

/** 一个候选账号为什么跳过（空是可用），同 core.Node.skip 加冷却：暂停 → 不接这个模型 → 冷却中。 */
function skipOf(a: MockAccount, model: string, now: number): string {
  if (a.paused) return "账号已暂停"
  if (!acceptsModel(a, model)) return "不支持该模型"
  if (a.cooldown && a.cooldown.until > now) {
    const d = new Date(a.cooldown.until + 8 * 3600_000)
    const p = (n: number) => String(n).padStart(2, "0")
    return `冷却中（${a.cooldown.kind} ${a.cooldown.reason} 到 ${d.getUTCFullYear()}-${p(d.getUTCMonth() + 1)}-${p(d.getUTCDate())} ${p(d.getUTCHours())}:${p(d.getUTCMinutes())}:${p(d.getUTCSeconds())}）`
  }
  return ""
}

/**
 * 一个阶段里挑账号的轮转顺序（只含没被跳过的）：fill_first 是先后；round_robin 按目标的先后轮；
 * weighted_round_robin 按权重平滑轮转目标（权重 3、1 是 甲 甲 乙 甲），轮到哪个目标取它下一个号。
 */
function rotation(stageNo: number, cands: C.RoutingCandidate[], strategy: C.RoutingStrategy): C.RoutingCandidate[] {
  const ready = stageNo < 0 ? cands : cands.filter((c) => c.stage === stageNo && (c.available || c.reason.startsWith("并发已满")))
  const groups = new Map<string, C.RoutingCandidate[]>()
  for (const c of ready) {
    const k = c.target ? `${c.target.type}:${c.target.target_id}` : ""
    ;(groups.get(k) ?? groups.set(k, []).get(k)!).push(c)
  }
  const keys = [...groups.keys()]
  if (strategy === "fill_first" || keys.length < 2) return ready
  // 平滑加权轮转：每轮每个目标的计数加权重，最大的出列、总权重减掉。
  const credit: Record<string, number> = Object.fromEntries(keys.map((k): [string, number] => [k, 0]))
  const weights: Record<string, number> = Object.fromEntries(keys.map((k): [string, number] => [k, strategy === "weighted_round_robin" ? groups.get(k)![0].target?.weight ?? 1 : 1]))
  const next: Record<string, number> = Object.fromEntries(keys.map((k): [string, number] => [k, 0]))
  const total = Object.values<number>(weights).reduce((n, w) => n + w, 0)
  const out: C.RoutingCandidate[] = []
  const length = ready.length
  for (let i = 0; i < length; i++) {
    for (const x of keys) credit[x] += weights[x]
    const k = [...keys].sort((a, b) => credit[b] - credit[a] || keys.indexOf(a) - keys.indexOf(b))[0]
    credit[k] -= total
    const list = groups.get(k)!
    out.push(list[next[k]++ % list.length])
  }
  return out
}

/**
 * POST /routing/simulate：{model, client?, reasoning_effort?}。不传 client 用第一个入口（Claude Code）；
 * 不认识的客户端、没写模型名回 400。
 */
export function simulate(b: C.RoutingInput): { status: number; body: C.RoutingSimulation | C.ErrorBody } {
  const model = b?.model?.trim() ?? ""
  if (!model) return { status: 400, body: { error: "请填写模型名" } }
  if (b.client && !clientDefs.some((c) => c.name === b.client)) return { status: 400, body: { error: `不认识的客户端 ${b.client}` } }
  const client = b.client || clientDefs[0].name
  const rule = byPosition().find((r) => r.enabled && matches(r.pattern, model))
  const now = Date.now()
  const nodes = accounts.filter(inSnapshot).sort((a, z) => a.id.localeCompare(z.id))

  // 每个号归哪个阶段、哪个目标：规则里的目标各归各的（跨阶段重复时按第一次出现的）；兜底的末阶段 target 是 null。
  const where = new Map<string, { stage: number; target: C.RoutingTarget | null }>()
  const warnings: string[] = []
  if (rule) {
    rule.stages.forEach((s, i) => s.targets.forEach((x) => {
      const own = nodes.filter((a) => (x.type === "account" ? a.id === x.target_id : a.platform === x.target_id))
      if (!own.length) warnings.push(`路由阶段 ${i + 1} 的目标 ${x.target_id} 当前没有可用账号`)
      for (const a of own) if (!where.has(a.id)) where.set(a.id, { stage: i, target: x })
    }))
    if (rule.on_exhausted === "fallback_all") for (const a of nodes) if (!where.has(a.id)) where.set(a.id, { stage: rule.stages.length, target: null })
  } else for (const a of nodes) where.set(a.id, { stage: 0, target: null }) // 没有规则命中：默认计划，全部账号

  const targetOrder = (c: C.RoutingCandidate) => (c.target ? rule?.stages[c.stage].targets.findIndex((x) => x.type === c.target!.type && x.target_id === c.target!.target_id) ?? 0 : 99)
  const candidates: C.RoutingCandidate[] = nodes.filter((a) => where.has(a.id)).map((a) => {
    const w = where.get(a.id)!
    const skip = skipOf(a, model, now)
    const c: C.RoutingCandidate = { account: a.id, platform: a.platform, stage: w.stage, target: w.target ? { ...w.target } : null, available: !skip, reason: skip }
    const limit = a.maxConcurrency || GLOBAL.max_concurrency
    if (!skip && limit > 0 && a.inUse >= limit) {
      c.available = false
      c.reason = `并发已满（${a.inUse}/${limit}）`
    }
    const up = upstreamModelOf(a, model)
    if (up !== model && skip !== "不支持该模型") c.upstream_model = up
    return c
  }).sort((a, z) => a.stage - z.stage || targetOrder(a) - targetOrder(z) || a.account.localeCompare(z.account))

  // 首选：占用并发前，第一个有能用的号的阶段里，轮转到的那个（并发满了也算，warnings 里提示）。
  const strategy = rule?.strategy || GLOBAL.strategy
  let next = ""
  const stagesNo = [...new Set(candidates.map((c) => c.stage))].sort((a, z) => a - z)
  for (const s of stagesNo) {
    const order = rotation(s, candidates, strategy)
    if (!order.length) continue
    const at = strategy === "fill_first" ? 0 : ((((rule?.id ?? 1) - 1) % order.length) + order.length) % order.length
    next = order[at]?.account ?? ""
    break
  }
  if (next) {
    const first = candidates.find((c) => c.account === next && c.reason.startsWith("并发已满"))
    if (first) warnings.push(`首个尝试账号 ${next} 并发已满，实际请求将等待或切换其他账号`)
  }
  return {
    status: 200,
    body: {
      model, client, route_key: model, next, rule_id: rule?.id ?? 0, rule_pattern: rule?.pattern ?? "",
      strategy, rebind_on: rule?.rebind_on || GLOBAL.rebind_on, on_exhausted: rule?.on_exhausted || "stop",
      candidates, warnings,
    },
  }
}
