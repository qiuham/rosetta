import * as React from "react"
import { Popover as PopoverPrimitive } from "@base-ui/react/popover"
import { ChevronDownIcon, ChevronUpIcon, PlayIcon, PlusIcon, RouteIcon, SearchIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/confirm-dialog"
import { PageHeader } from "@/components/page-header"
import { PlatformIcon } from "@/components/platform-tag"
import { EmptyState, LoadError } from "@/components/states"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import {
  api,
  type Account,
  type OnExhausted,
  type RebindOn,
  type RoutingInput,
  type RoutingRule,
  type RoutingRuleInput,
  type RoutingRules,
  type RoutingSimulation,
  type RoutingStrategy,
  type RoutingTarget,
  type RoutingTargetType,
  type TypeItem,
} from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { platformDoc, platformLabel, setTypes, useTypes } from "@/lib/vendor"
import { cn } from "@/lib/utils"

type DraftTarget = {
  type: RoutingTargetType
  target_id: string
  weight: string
  /** 非加权策略不编辑权重；输入框留下的空值也不能把已存权重清掉。 */
  savedWeight: number
}
type DraftStage = { targets: DraftTarget[] }
type Draft = {
  id?: number
  pattern: string
  enabled: boolean
  stages: DraftStage[]
  strategy: RoutingStrategy
  rebind_on: RebindOn
  on_exhausted: OnExhausted
  note: string
}

const maxWeight = 4_294_967_295

function readWeight(value: string) {
  const n = Number(value)
  return Number.isSafeInteger(n) && n > 0 && n <= maxWeight ? n : null
}

function makeTarget(type: RoutingTargetType): DraftTarget {
  return { type, target_id: "", weight: "1", savedWeight: 1 }
}

function makeStage(platforms: TypeItem[], type?: RoutingTargetType): DraftStage {
  const targetType = type ?? (platforms.length ? "platform" : "account")
  return { targets: [makeTarget(targetType)] }
}

const strategyLabels = {
  round_robin: "等权轮询",
  weighted_round_robin: "加权轮询",
  fill_first: "按顺序选择",
} as const

const rebindLabels = {
  any: "任意失败时改绑",
  quota: "配额类失败时改绑",
  never: "禁止改绑",
} as const

const exhaustedLabels = {
  stop: "返回错误",
  fallback_all: "回退其他账号",
} as const

const effortOptions = [
  { value: "default", label: "客户端默认" },
  { value: "minimal", label: "minimal" },
  { value: "low", label: "low" },
  { value: "medium", label: "medium" },
  { value: "high", label: "high" },
  { value: "xhigh", label: "xhigh" },
  { value: "max", label: "max" },
]

const strategyItems = [
  { value: "default", label: "系统默认" },
  { value: "fill_first", label: "按顺序选择" },
  { value: "round_robin", label: "等权轮询" },
  { value: "weighted_round_robin", label: "加权轮询" },
]

const rebindItems = [
  { value: "default", label: "系统默认" },
  { value: "any", label: rebindLabels.any },
  { value: "quota", label: rebindLabels.quota },
  { value: "never", label: rebindLabels.never },
]

const exhaustedItems = [
  { value: "stop", label: "返回错误" },
  { value: "fallback_all", label: "回退其他账号" },
]

function draftOf(r: RoutingRule): Draft {
  return {
    id: r.id,
    pattern: r.pattern,
    enabled: r.enabled,
    stages: r.stages.map((stage) => ({
      targets: stage.targets.map((t) => ({
        type: t.type,
        target_id: t.target_id,
        weight: String(t.weight),
        savedWeight: t.weight,
      })),
    })),
    strategy: r.strategy,
    rebind_on: r.rebind_on,
    on_exhausted: r.on_exhausted,
    note: r.note,
  }
}

function blankDraft(platforms: TypeItem[]): Draft {
  return {
    pattern: "",
    enabled: true,
    stages: [makeStage(platforms)],
    strategy: "",
    rebind_on: "",
    on_exhausted: "stop",
    note: "",
  }
}

const hasWildcard = (pattern: string) => /[*?[\\]/.test(pattern)

function patternKind(pattern: string) {
  if (pattern === "*") return "全匹配"
  if (hasWildcard(pattern)) return "通配匹配"
  return "精确匹配"
}

function globRegex(pattern: string) {
  const esc = (c: string) => c.replace(/[^A-Za-z0-9_/-]/g, (x) => `\\${x}`)
  let re = "^"
  for (let i = 0; i < pattern.length; i++) {
    const c = pattern[i]
    if (c === "*") re += "[^/]*"
    else if (c === "?") re += "[^/]"
    else if (c === "\\") {
      if (i + 1 >= pattern.length) return null
      re += esc(pattern[++i])
    } else if (c === "[") {
      let j = i + 1
      let neg = false
      if (pattern[j] === "^" || pattern[j] === "!") { neg = true; j++ }
      if (j >= pattern.length || pattern[j] === "]") return null
      const start = j
      while (j < pattern.length && pattern[j] !== "]") j++
      if (j >= pattern.length) return null
      re += `[${neg ? "^" : ""}${pattern.slice(start, j)}]`
      i = j
    } else re += esc(c)
  }
  try {
    return new RegExp(`${re}$`)
  } catch {
    return null
  }
}

function patternMatches(pattern: string, value: string) {
  return globRegex(pattern)?.test(value) ?? false
}

/** 这条规则会不会被前面的启用规则完全覆盖（同后端 admin.shadowedBy）。 */
function shadowedBy(pattern: string, above: RoutingRule[]) {
  const trimmed = pattern.trim()
  if (!trimmed) return null
  for (const rule of above) {
    if (!rule.enabled) continue
    if (!hasWildcard(trimmed)) {
      if (patternMatches(rule.pattern, trimmed)) return rule
      continue
    }
    if (!rule.pattern.endsWith("*")) continue
    const prefix = rule.pattern.slice(0, -1)
    if (hasWildcard(prefix) || !trimmed.startsWith(prefix)) continue
    if (!/[/[\\]/.test(trimmed.slice(prefix.length))) return rule
  }
  return null
}

function strategyLabel(strategy: RoutingStrategy) {
  return strategy ? strategyLabels[strategy] : "系统默认"
}

function rebindLabel(rebind: RebindOn) {
  return rebind ? rebindLabels[rebind] : "系统默认"
}

function exhaustedLabel(value: OnExhausted) {
  return value === "fallback_all" ? exhaustedLabels.fallback_all : exhaustedLabels.stop
}

function optionLabel(items: { value: string; label: string }[], value: unknown, fallback = "") {
  return items.find((item) => item.value === String(value ?? ""))?.label ?? fallback
}

function rebindHint(rebind: RebindOn) {
  switch (rebind) {
    case "any": return "任意失败并切换到新账号成功后改绑。"
    case "quota": return "限流、额度、鉴权、键不支持或停用才改绑；5xx、容量、网络错误不改绑。"
    case "never": return "始终使用原绑定账号，失败也不切换。"
    default: return ""
  }
}

function accountStatus(account: Account | undefined) {
  if (!account) return "不存在"
  if (account.paused) return "已暂停"
  if (!account.enabled) return "已停用"
  if (account.cooldown) return "冷却中"
  if (account.credential_state && account.credential_state !== "ok") return "凭据异常"
  return ""
}

function isAccountAvailable(account: Account) {
  return account.enabled && !account.paused && !account.cooldown && (!account.credential_state || account.credential_state === "ok")
}

/** 草稿转接口正文。非加权策略也原样送回有效权重，避免继承全局策略时清掉已有值。 */
function bodyOf(d: Draft): RoutingRuleInput {
  return {
    pattern: d.pattern.trim(),
    enabled: d.enabled,
    stages: d.stages.map((stage) => ({
      targets: stage.targets.map((t) => ({
        type: t.type,
        target_id: t.target_id,
        weight: readWeight(t.weight) ?? t.savedWeight,
      })),
    })),
    strategy: d.strategy,
    rebind_on: d.rebind_on,
    on_exhausted: d.on_exhausted,
    note: d.note.trim(),
  }
}

/** 每个目标实际拿到的账号数：和后端一样，一个账号只归它第一次出现的那个目标。 */
function effectiveTargetCounts(stages: { targets: { type: RoutingTargetType; target_id: string }[] }[], accounts: Account[]) {
  const seen = new Set<string>()
  return stages.map((stage) => stage.targets.map((target) => {
    const ids = target.type === "platform"
      ? accounts.filter((account) => account.platform === target.target_id && !seen.has(account.id)).map((account) => account.id)
      : target.target_id && accounts.some((account) => account.id === target.target_id) && !seen.has(target.target_id) ? [target.target_id] : []
    for (const id of ids) seen.add(id)
    return ids.length
  }))
}

/** 每个目标实际归属的账号（按首次出现去重；只算路由快照里的号）和其中可用的个数。 */
function effectiveTargetStats(stages: { targets: { type: RoutingTargetType; target_id: string }[] }[], accounts: Account[]) {
  const pool = accounts.filter((account) => account.enabled || account.paused)
  const seen = new Set<string>()
  return stages.map((stage) => stage.targets.map((target) => {
    const own = target.type === "platform"
      ? pool.filter((account) => account.platform === target.target_id && !seen.has(account.id))
      : pool.filter((account) => account.id === target.target_id && !seen.has(account.id))
    for (const account of own) seen.add(account.id)
    return { total: own.length, available: own.filter(isAccountAvailable).length }
  }))
}

/** 这个目标为什么分不到账号：找出先占用了它的更早目标（阶段 / 同阶段靠前目标）。 */
function targetClaimedBy(stages: DraftStage[], accounts: Account[], stageIndex: number, targetIndex: number) {
  const ids = (target: { type: RoutingTargetType; target_id: string }) =>
    target.type === "platform" ? accounts.filter((a) => a.platform === target.target_id).map((a) => a.id) : [target.target_id]
  const want = new Set(ids(stages[stageIndex].targets[targetIndex]))
  for (let si = 0; si <= stageIndex; si++) {
    for (let ti = 0; ti < stages[si].targets.length; ti++) {
      if (si === stageIndex && ti >= targetIndex) break
      if (ids(stages[si].targets[ti]).some((id) => want.has(id))) return { stage: si, target: ti }
    }
  }
  return null
}

/** 网关 → 路由：按规则顺序匹配模型，再在匹配规则的阶段和目标里选账号。 */
export function RoutingPage() {
  const guard = useGuard()
  const rulesLoad = useLoad(api.routingRules)
  const types = useLoad(api.types)
  const accounts = useLoad(api.accounts)
  useTypes()

  const [editing, setEditing] = React.useState<Draft | null>(null)
  const [deleting, setDeleting] = React.useState<RoutingRule | null>(null)
  const [reordering, setReordering] = React.useState(false)
  const [busyRule, setBusyRule] = React.useState<number | null>(null)
  const [expanded, setExpanded] = React.useState<Set<number>>(() => new Set())
  const [model, setModel] = React.useState("")
  const [clientChoice, setClientChoice] = React.useState("")
  const [effort, setEffort] = React.useState("")
  const [sim, setSim] = React.useState<RoutingSimulation | null>(null)
  const [simError, setSimError] = React.useState("")
  const [simming, setSimming] = React.useState(false)
  const simSeq = React.useRef(0)
  const simInputRef = React.useRef<HTMLInputElement>(null)

  const list = React.useMemo(
    () => [...(rulesLoad.data?.rules ?? [])].sort((a, b) => a.position - b.position || a.id - b.id),
    [rulesLoad.data],
  )
  const platforms = React.useMemo(
    () => types.data?.types.filter((t) => t.kind === "platform") ?? [],
    [types.data],
  )
  const clients = React.useMemo(
    () => types.data?.types.filter((t) => t.kind === "client") ?? [],
    [types.data],
  )
  const accts = accounts.data?.accounts ?? []
  const client = clients.some((item) => item.name === clientChoice) ? clientChoice : clients[0]?.name ?? ""

  React.useEffect(() => {
    if (types.data) setTypes(types.data.types)
  }, [types.data])

  const invalidateSim = () => { simSeq.current++; setSim(null); setSimError(""); setSimming(false) }

  const executeSim = async (nextModel: string, nextClient: string, nextEffort: string) => {
    if (!nextModel.trim() || !nextClient) return
    const seq = ++simSeq.current
    setSimming(true)
    setSimError("")
    const input: RoutingInput = { model: nextModel.trim(), client: nextClient, reasoning_effort: nextEffort }
    try {
      const res = await guard(() => api.simulateRouting(input))
      if (seq === simSeq.current) setSim(res)
    } catch (err) {
      if (seq === simSeq.current) { setSim(null); setSimError(err instanceof Error ? err.message : String(err)) }
    } finally {
      if (seq === simSeq.current) setSimming(false)
    }
  }

  const rerunSimulation = () => {
    if (!model.trim() || !client) return
    if (!sim && !simError && !simming) return
    simSeq.current++
    void executeSim(model, client, effort)
  }

  const toggleEnabled = async (rule: RoutingRule, enabled: boolean) => {
    if (busyRule !== null) return
    setBusyRule(rule.id)
    try {
      const res = await guard(() => api.updateRoutingRule(rule.id, bodyOf({ ...draftOf(rule), enabled })))
      rulesLoad.update(res)
      toast.success(enabled ? `已启用规则 ${rule.pattern}` : `已停用规则 ${rule.pattern}`)
      rerunSimulation()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally {
      setBusyRule(null)
    }
  }

  const moveRuleTo = async (from: number, to: number) => {
    if (reordering || from === to || to < 0 || to >= list.length) return
    const ids = list.map((r) => r.id)
    const [id] = ids.splice(from, 1)
    ids.splice(to, 0, id)
    setReordering(true)
    try {
      const res = await guard(() => api.reorderRoutingRules(ids))
      rulesLoad.update(res)
      toast.success("规则顺序已更新")
      rerunSimulation()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally {
      setReordering(false)
    }
  }

  const simulateRule = (rule: RoutingRule) => {
    document.querySelector('[data-slot="routing-sim-card"]')?.scrollIntoView({ behavior: "smooth", block: "start" })
    if (!hasWildcard(rule.pattern)) {
      invalidateSim()
      setModel(rule.pattern)
      void executeSim(rule.pattern, client, effort)
      return
    }
    const prefix = rule.pattern.replace(/\*+$/, "")
    invalidateSim()
    setModel(prefix)
    requestAnimationFrame(() => {
      const input = simInputRef.current
      if (!input) return
      input.focus()
      input.setSelectionRange(prefix.length, prefix.length)
    })
  }

  const openNew = () => setEditing(blankDraft(platforms))

  const clientItems = clients.map((item) => ({ value: item.name, label: item.title || item.name }))

  return (
    <>
      <PageHeader
        title="路由"
        description="按规则顺序匹配模型，并按路由阶段选择账号。"
        actions={<Button size="sm" onClick={openNew} disabled={types.loading || accounts.loading}><PlusIcon data-icon="inline-start" />新建规则</Button>}
      />
      {rulesLoad.error ? <LoadError message={rulesLoad.error} onRetry={rulesLoad.reload} /> : null}
      {types.error ? <LoadError message={types.error} onRetry={types.reload} /> : null}
      {accounts.error ? <LoadError message={accounts.error} onRetry={accounts.reload} /> : null}

      <Card data-slot="routing-sim-card">
        <CardContent className="flex flex-col gap-3 p-4 sm:p-5">
          <div>
            <h2 className="text-sm font-medium">路由模拟</h2>
            <p className="mt-0.5 text-xs text-muted-foreground">查看规则匹配和账号选择结果，不发送上游请求</p>
          </div>
          <form className="grid gap-3 md:grid-cols-[minmax(0,1fr)_minmax(9rem,0.55fr)_minmax(8rem,0.45fr)_auto] md:items-end"
            onSubmit={(e) => { e.preventDefault(); void executeSim(model, client, effort) }}>
            <Field>
              <FieldLabel htmlFor="routing-sim-model">模型</FieldLabel>
              <Input ref={simInputRef} id="routing-sim-model" className="font-mono" placeholder="输入模型名称" value={model}
                onChange={(e) => { invalidateSim(); setModel(e.target.value) }} aria-label="模拟的模型名" />
            </Field>
            <Field>
              <FieldLabel>客户端</FieldLabel>
              <Select value={client} items={clientItems} onValueChange={(value) => { invalidateSim(); setClientChoice(String(value ?? "")) }}>
                <SelectTrigger className="w-full" aria-label="模拟客户端"><SelectValue placeholder="选择客户端">{(value) => optionLabel(clientItems, value, "选择客户端")}</SelectValue></SelectTrigger>
                <SelectContent>
                  {clientItems.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                </SelectContent>
              </Select>
            </Field>
            <Field>
              <FieldLabel>推理强度</FieldLabel>
              <Select value={effort || "default"} items={effortOptions} onValueChange={(value) => { invalidateSim(); setEffort(value === "default" ? "" : String(value ?? "")) }}>
                <SelectTrigger className="w-full" aria-label="模拟推理强度"><SelectValue>{(value) => optionLabel(effortOptions, value, "客户端默认")}</SelectValue></SelectTrigger>
                <SelectContent>
                  {effortOptions.map((option) => <SelectItem key={option.value} value={option.value}>{option.label}</SelectItem>)}
                </SelectContent>
              </Select>
            </Field>
            <Button size="sm" type="submit" className="w-full md:w-auto" disabled={!model.trim() || !client || simming}>
              {simming ? <Spinner data-icon="inline-start" /> : null}模拟
            </Button>
          </form>
          {simError ? <p role="alert" className="text-sm text-destructive">{simError}</p> : null}
          {sim ? <SimulationResult simulation={sim} clientTitle={clients.find((item) => item.name === sim.client)?.title ?? sim.client} onClose={() => { simSeq.current++; setSim(null); setSimming(false) }} /> : null}
        </CardContent>
      </Card>

      {!list.length && !rulesLoad.loading ? (
        <EmptyState title="暂无路由规则" icon={<RouteIcon />}
          action={<Button size="sm" onClick={openNew} disabled={types.loading || accounts.loading}><PlusIcon data-icon="inline-start" />新建规则</Button>}>
          未配置规则时使用默认账号池
        </EmptyState>
      ) : null}

      {list.length ? (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
          <span>共 {list.length} 条规则 · {list.filter((r) => r.enabled).length} 条启用</span>
          {list.some((r) => r.enabled && r.shadowed_by) ? (
            <span className="text-amber-700 dark:text-amber-400">{list.filter((r) => r.enabled && r.shadowed_by).length} 条被前序规则覆盖</span>
          ) : null}
        </div>
      ) : null}

      <div className="grid gap-3">
        {list.map((rule, index) => {
          const shadow = rule.enabled && rule.shadowed_by ? list.find((item) => item.id === rule.shadowed_by) : undefined
          const shadowIndex = shadow ? list.findIndex((item) => item.id === shadow.id) : -1
          return (
            <RuleCard key={rule.id} rule={rule} index={index} shadow={shadow} shadowIndex={shadowIndex}
              expanded={expanded.has(rule.id)} onToggleExpand={() => setExpanded((prev) => {
                const next = new Set(prev)
                if (next.has(rule.id)) next.delete(rule.id)
                else next.add(rule.id)
                return next
              })}
              platforms={platforms} accounts={accts} busy={busyRule === rule.id || reordering} canMoveUp={index > 0} canMoveDown={index < list.length - 1}
              onToggle={(enabled) => void toggleEnabled(rule, enabled)} onEdit={() => setEditing(draftOf(rule))} onDelete={() => setDeleting(rule)}
              onMoveUp={() => void moveRuleTo(index, index - 1)} onMoveDown={() => void moveRuleTo(index, index + 1)}
              onMoveAbove={shadowIndex >= 0 && shadowIndex < index ? () => void moveRuleTo(index, shadowIndex) : undefined}
              onSimulate={() => simulateRule(rule)} />
          )
        })}
      </div>

      {editing ? (
        <RuleDialog key={editing.id ?? "new"} draft={editing} rules={list} onOpenChange={(open) => { if (!open) setEditing(null) }}
          platforms={platforms} accounts={accts}
          onSaved={(res) => { rulesLoad.update(res); setEditing(null); rerunSimulation() }} guard={guard} />
      ) : null}

      <ConfirmDialog open={deleting !== null} onOpenChange={(open) => { if (!open) setDeleting(null) }}
        title={`删除路由规则 ${deleting?.pattern ?? ""}？`} confirmText="删除"
        description="删除后将顺延匹配后续规则或默认账号池。"
        onConfirm={async () => {
          const res = await guard(() => api.deleteRoutingRule(deleting!.id))
          rulesLoad.update(res)
          toast.success("已删除")
          rerunSimulation()
        }} />
    </>
  )
}

function RuleCard({ rule, index, shadow, shadowIndex, expanded, onToggleExpand, platforms, accounts, busy, canMoveUp, canMoveDown, onToggle, onEdit, onDelete, onMoveUp, onMoveDown, onMoveAbove, onSimulate }: {
  rule: RoutingRule
  index: number
  shadow?: RoutingRule
  shadowIndex: number
  expanded: boolean
  onToggleExpand: () => void
  platforms: TypeItem[]
  accounts: Account[]
  busy: boolean
  canMoveUp: boolean
  canMoveDown: boolean
  onToggle: (enabled: boolean) => void
  onEdit: () => void
  onDelete: () => void
  onMoveUp: () => void
  onMoveDown: () => void
  onMoveAbove?: () => void
  onSimulate: () => void
}) {
  const weighted = rule.strategy === "weighted_round_robin"
  const targetStats = effectiveTargetStats(rule.stages, accounts)
  const customMeta = [
    rule.strategy ? `选择策略：${strategyLabel(rule.strategy)}` : "",
    rule.rebind_on ? `会话改绑：${rebindLabel(rule.rebind_on)}` : "",
  ].filter(Boolean)

  const targetChip = (target: RoutingTarget, stageIndex: number, targetIndex: number, pct?: number) => {
    const stat = targetStats[stageIndex]?.[targetIndex] ?? { total: 0, available: 0 }
    if (target.type === "platform") {
      const platform = platforms.find((p) => p.name === target.target_id)
      const { total, available } = stat
      return (
        <span key={`${target.type}-${target.target_id}-${targetIndex}`} className="inline-flex max-w-full items-center gap-1.5 rounded-md border bg-background px-2 py-1 text-xs">
          <PlatformIcon platform={platform} className="size-3.5" />
          <span className="truncate">{platform?.title ?? target.target_id}</span>
          <span className={cn("text-muted-foreground", total === 0 && "text-amber-700 dark:text-amber-400")}>
            · {total === 0 ? "0 个账号" : available === total ? `${total} 个账号` : `${available}/${total} 可用`}
          </span>
          {weighted ? <span className="text-muted-foreground">· 权重 {target.weight}{pct !== undefined ? `（${pct}%）` : ""}</span> : null}
        </span>
      )
    }
    const account = accounts.find((a) => a.id === target.target_id)
    const status = accountStatus(account)
    return (
      <span key={`${target.type}-${target.target_id}-${targetIndex}`} className="inline-flex max-w-full items-center gap-1.5 rounded-md border bg-background px-2 py-1 text-xs">
        <PlatformIcon platform={platformDoc(account?.platform)} className="size-3.5" />
        <span className="break-all font-mono">{target.target_id || "未选择"}</span>
        {account?.platform ? <span className="text-muted-foreground">{platformLabel(account.platform)}</span> : null}
        {status ? <span className="text-amber-700 dark:text-amber-400">{status}</span> : null}
        {weighted ? <span className="text-muted-foreground">· 权重 {target.weight}{pct !== undefined ? `（${pct}%）` : ""}</span> : null}
      </span>
    )
  }

  return (
    <Card data-rule={rule.id} className={cn("overflow-hidden", !rule.enabled && "border-dashed bg-muted/20 opacity-80")}>
      <CardHeader className="pb-3">
        <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
          <div className="flex min-w-0 flex-col gap-1.5">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs text-muted-foreground">规则顺序 {index + 1}</span>
              <CardTitle className="break-all font-mono text-base">{rule.pattern}</CardTitle>
              <Badge variant="outline" className="h-5 rounded-md px-1.5 text-[11px] font-normal">{patternKind(rule.pattern)}</Badge>
              {!rule.enabled ? <Badge variant="secondary">已停用</Badge> : null}
              {shadow ? <Badge variant="secondary" className="text-amber-700 dark:text-amber-400">被前序规则覆盖</Badge> : null}
            </div>
            {rule.note ? <CardDescription>{rule.note}</CardDescription> : null}
          </div>
          <div className="flex shrink-0 flex-wrap items-center gap-1">
            <Button variant="ghost" size="icon-sm" title="模拟此规则" aria-label={`模拟规则 ${rule.pattern}`} onClick={onSimulate}><PlayIcon /></Button>
            <Button variant="ghost" size="icon-sm" disabled={busy || !canMoveUp} title="上移" aria-label={`上移规则 ${rule.pattern}`} onClick={onMoveUp}><ChevronUpIcon /></Button>
            <Button variant="ghost" size="icon-sm" disabled={busy || !canMoveDown} title="下移" aria-label={`下移规则 ${rule.pattern}`} onClick={onMoveDown}><ChevronDownIcon /></Button>
            <Switch checked={rule.enabled} disabled={busy} onCheckedChange={(value) => onToggle(value)} aria-label={`启用规则 ${rule.pattern}`} />
            <Button variant="outline" size="sm" onClick={onEdit}>编辑</Button>
            <Button variant="ghost" size="icon-sm" aria-label={`删除规则 ${rule.pattern}`} onClick={onDelete}><Trash2Icon /></Button>
          </div>
        </div>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {shadow ? (
          <div className="flex flex-wrap items-center justify-between gap-2 rounded-md border-l-2 border-amber-500 bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-400" data-shadowed-by={rule.shadowed_by}>
            <span>被前序规则 <code className="font-mono font-medium">{shadow.pattern}</code> 覆盖，不会匹配</span>
            {onMoveAbove ? <Button type="button" variant="outline" size="xs" onClick={onMoveAbove}>移到规则顺序 {shadowIndex + 1} 上方</Button> : null}
          </div>
        ) : null}
        {customMeta.length ? <div className="flex flex-wrap gap-x-3 gap-y-1 text-xs text-muted-foreground">{customMeta.map((item) => <span key={item}>{item}</span>)}</div> : null}
        <div className="flex flex-col gap-2">
          {expanded ? (
            <div className="flex flex-col gap-2">
              {rule.stages.map((stage, stageIndex) => {
                const total = stage.targets.reduce((sum, t) => sum + t.weight, 0)
                return (
                  <div key={stageIndex} className="flex flex-wrap items-center gap-2 rounded-lg bg-muted/35 px-3 py-2">
                    <span className="w-12 shrink-0 text-xs text-muted-foreground">阶段 {stageIndex + 1}</span>
                    {stage.targets.map((target, targetIndex) => targetChip(target, stageIndex, targetIndex, weighted && total > 0 ? Math.round((target.weight / total) * 100) : undefined))}
                  </div>
                )
              })}
              <div className="flex items-center gap-2 px-3 text-xs text-muted-foreground">
                <span className="w-12 shrink-0" />
                <span>{rule.on_exhausted === "fallback_all" ? "耗尽后回退其他账号" : "耗尽后返回错误"}</span>
              </div>
            </div>
          ) : (
            <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1.5">
              {rule.stages.map((stage, stageIndex) => {
                const total = stage.targets.reduce((sum, t) => sum + t.weight, 0)
                return (
                  <React.Fragment key={stageIndex}>
                    {stageIndex > 0 ? <span className="px-0.5 text-xs text-muted-foreground">→</span> : null}
                    <span className="flex flex-wrap items-center gap-1.5">
                      <span className="text-[11px] text-muted-foreground">阶段 {stageIndex + 1}</span>
                      {stage.targets.map((target, targetIndex) => targetChip(target, stageIndex, targetIndex, weighted && total > 0 ? Math.round((target.weight / total) * 100) : undefined))}
                    </span>
                  </React.Fragment>
                )
              })}
              <span className="px-0.5 text-xs text-muted-foreground">→</span>
              <span className="text-xs text-muted-foreground">{rule.on_exhausted === "fallback_all" ? "回退其他账号" : "返回错误"}</span>
            </div>
          )}
          {!rule.stages.length || rule.stages.some((stage) => !stage.targets.length)
            ? <p className="text-xs text-destructive">存在未配置目标的阶段</p>
            : null}
        </div>
        <Button type="button" variant="ghost" size="xs" className="w-fit text-muted-foreground" onClick={onToggleExpand}>
          {expanded ? "收起详情" : "展开详情"}
        </Button>
      </CardContent>
    </Card>
  )
}

function SimulationResult({ simulation: sim, clientTitle, onClose }: { simulation: RoutingSimulation; clientTitle: string; onClose: () => void }) {
  const nextCandidate = sim.candidates.find((candidate) => candidate.account === sim.next)
  const hasNext = Boolean(sim.next)
  const nextUnavailable = nextCandidate && !nextCandidate.available
  const tone = !hasNext ? "bg-destructive" : nextUnavailable ? "bg-amber-500" : "bg-emerald-500"

  const groups = React.useMemo(() => {
    const map = new Map<string, { key: string; label: string; candidates: RoutingSimulation["candidates"] }>()
    for (const candidate of sim.candidates) {
      const key = candidate.target ? `stage:${candidate.stage}` : sim.rule_id ? "fallback" : "default"
      const label = candidate.target ? `阶段 ${candidate.stage + 1}` : sim.rule_id ? "回退其他账号" : "默认账号池"
      if (!map.has(key)) map.set(key, { key, label, candidates: [] })
      map.get(key)!.candidates.push(candidate)
    }
    return [...map.values()]
  }, [sim])

  const locate = () => {
    if (!sim.rule_id) return
    document.querySelector(`[data-rule="${sim.rule_id}"]`)?.scrollIntoView({ behavior: "smooth", block: "center" })
  }

  return (
    <div className="flex flex-col gap-3 rounded-lg border bg-muted/20 p-3" data-slot="routing-sim-result">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex min-w-0 items-start gap-2.5">
          <span className={cn("mt-1.5 size-2 shrink-0 rounded-full", tone)} aria-hidden />
          <div className="min-w-0">
            <p className="text-sm font-medium leading-relaxed">
              {sim.rule_id
                ? <>匹配规则 <code className="rounded bg-muted px-1 py-0.5 font-mono text-xs">{sim.rule_pattern}</code> · {patternKind(sim.rule_pattern)}</>
                : "未匹配路由规则，使用默认账号池"}
              {sim.next
                ? <> → 首个尝试 <span className="font-mono text-xs">{sim.next}</span>{nextUnavailable ? `（${nextCandidate?.reason}）` : ""}</>
                : " → 无可用账号"}
            </p>
            <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-muted-foreground">
              <span>客户端：{clientTitle || sim.client || "-"}</span>
              {sim.route_key && sim.route_key !== sim.model ? <><span aria-hidden>·</span><span>路由键：<code className="font-mono text-foreground">{sim.route_key}</code></span></> : null}
              <span aria-hidden>·</span><span>选择策略：{strategyLabel(sim.strategy)}</span>
              <span aria-hidden>·</span><span>会话改绑：{rebindLabel(sim.rebind_on)}</span>
              <span aria-hidden>·</span><span>耗尽处理：{exhaustedLabel(sim.on_exhausted)}</span>
            </div>
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {sim.rule_id ? <Button type="button" variant="outline" size="xs" onClick={locate}>定位规则</Button> : null}
          <Button type="button" variant="ghost" size="xs" onClick={onClose}>收起结果</Button>
        </div>
      </div>
      {sim.warnings.length ? (
        <div className="flex flex-col gap-1 rounded-md border-l-2 border-amber-500 bg-amber-500/10 px-3 py-2" data-slot="routing-sim-warnings">
          {sim.warnings.map((warning, index) => <p key={`${index}-${warning}`} className="text-xs text-amber-700 dark:text-amber-400">{warning}</p>)}
        </div>
      ) : null}
      <div className="flex flex-col gap-3">
        <div>
          <h3 className="text-sm font-medium">候选账号</h3>
          <p className="mt-0.5 text-xs text-muted-foreground">按路由阶段和路由目标分组展示，不代表实际尝试顺序。</p>
        </div>
        {groups.length ? groups.map((group) => (
          <CandidateGroup key={group.key} label={group.label} candidates={group.candidates} next={sim.next} ruleId={sim.rule_id} weighted={sim.strategy === "weighted_round_robin"} />
        )) : <p className="text-xs text-muted-foreground">无候选账号</p>}
      </div>
    </div>
  )
}

function CandidateGroup({ label, candidates, next, ruleId, weighted }: { label: string; candidates: RoutingSimulation["candidates"]; next: string; ruleId: number; weighted: boolean }) {
  const [showAll, setShowAll] = React.useState(false)
  const available = candidates.filter((candidate) => candidate.available)
  const visible = candidates.filter((candidate) => candidate.available || candidate.account === next)
  const hasVisible = visible.length > 0
  const hiddenUnavailable = hasVisible ? candidates.filter((candidate) => !candidate.available && candidate.account !== next) : []
  const list = showAll || !hasVisible ? candidates : visible

  return (
    <section className="flex flex-col gap-1.5" data-sim-group={label}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2 text-xs">
          <Badge variant="outline" className="h-5 rounded-md px-1.5 text-[11px] font-normal">{label}</Badge>
          <span className="text-muted-foreground">{available.length}/{candidates.length} 可用</span>
        </div>
        {hiddenUnavailable.length > 0 ? (
          <Button type="button" variant="ghost" size="xs" className="text-muted-foreground" onClick={() => setShowAll((v) => !v)}>
            {showAll ? "收起不可用账号" : `展开 ${hiddenUnavailable.length} 个不可用账号`}
          </Button>
        ) : null}
      </div>
      <div className="overflow-hidden rounded-md border bg-background">
        {list.map((candidate, index) => {
          const account = candidate.account
          const isNext = account === next
          const concurrency = !candidate.available && candidate.reason.startsWith("并发已满")
          return (
            <div key={`${candidate.stage}-${account}-${index}`} data-candidate={account} data-stage={candidate.stage}
              className={cn("flex flex-wrap items-center gap-x-2 gap-y-1 px-2.5 py-2 text-xs", index > 0 && "border-t")}>
              <span className={cn("size-1.5 shrink-0 rounded-full", candidate.available ? "bg-emerald-500" : concurrency ? "bg-amber-500" : "bg-destructive")} aria-hidden />
              <PlatformIcon platform={platformDoc(candidate.platform)} className="size-3.5" />
              <span className="font-mono font-medium">{account}</span>
              <span className="text-muted-foreground">{platformLabel(candidate.platform)}</span>
              {isNext ? <Badge variant="secondary" className="h-4 px-1 text-[10px]">首个尝试</Badge> : null}
              {candidate.target ? (
                <span className="text-muted-foreground">
                  · 目标：{candidate.target.type === "platform" ? `平台目标 ${platformLabel(candidate.target.target_id)}` : `账号目标 ${candidate.target.target_id}`}
                </span>
              ) : (
                <span className="text-muted-foreground">· 来源：{ruleId ? "回退其他账号" : "默认账号池"}</span>
              )}
              {weighted && candidate.target ? <span className="text-muted-foreground">· 权重 {candidate.target.weight}</span> : null}
              {candidate.upstream_model ? <span className="text-muted-foreground">· 上游模型 <code className="font-mono text-foreground">{candidate.upstream_model}</code></span> : null}
              <span className={cn("ml-auto shrink-0 font-medium", candidate.available ? "text-emerald-600 dark:text-emerald-400" : concurrency ? "text-amber-700 dark:text-amber-400" : "text-destructive")}>
                {candidate.available ? "可用" : concurrency ? candidate.reason : `不可用：${candidate.reason}`}
              </span>
            </div>
          )
        })}
      </div>
    </section>
  )
}

type TargetOption = {
  value: string
  kind: RoutingTargetType
  id: string
  label: string
  search: string
  note: string
  disabled?: boolean
}

function TargetPicker({ options, value, ariaLabel, placeholder, onSelect }: {
  options: TargetOption[]
  value: string
  ariaLabel: string
  placeholder: string
  onSelect: (option: TargetOption) => void
}) {
  const [open, setOpen] = React.useState(false)
  const [q, setQ] = React.useState("")
  const current = options.find((option) => option.value === value)
  const missing = value !== "" && !current
  const filtered = options.filter((option) => !q.trim() || option.search.toLowerCase().includes(q.trim().toLowerCase()))
  const platforms = filtered.filter((option) => option.kind === "platform" && !option.disabled)
  const accounts = filtered.filter((option) => option.kind === "account" && !option.disabled)
  const disabled = filtered.filter((option) => option.disabled)
  const label = current?.label ?? (missing ? `${value.split(":").slice(1).join(":")}（不存在）` : "")

  const group = (title: string, items: TargetOption[]) => {
    if (!items.length) return null
    return (
      <div className="flex flex-col gap-0.5">
        <div className="px-2 py-1 text-[11px] font-medium text-muted-foreground">{title}</div>
        {items.map((option) => (
          <button key={option.value} type="button" role="option" aria-selected={option.value === value}
            className="flex w-full items-center gap-2 rounded-md px-2 py-1.5 text-left text-sm hover:bg-accent"
            onClick={() => { onSelect(option); setOpen(false); setQ("") }}>
            <span className="min-w-0 flex-1 truncate">{option.label}</span>
            {option.note ? <span className="shrink-0 text-xs text-muted-foreground">{option.note}</span> : null}
          </button>
        ))}
      </div>
    )
  }

  return (
    <PopoverPrimitive.Root open={open} onOpenChange={(next) => { setOpen(next); if (!next) setQ("") }}>
      <PopoverPrimitive.Trigger render={<button type="button" role="combobox" aria-label={ariaLabel} aria-haspopup="listbox" aria-expanded={open} />}
        className="flex h-8 w-full min-w-0 items-center justify-between gap-1.5 rounded-lg border border-input bg-transparent px-2.5 text-left text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50">
        <span className={cn("truncate", !label && "text-muted-foreground")}>{label || placeholder}</span>
        <ChevronDownIcon className="size-4 shrink-0 text-muted-foreground" />
      </PopoverPrimitive.Trigger>
      <PopoverPrimitive.Portal>
        <PopoverPrimitive.Positioner side="bottom" align="start" sideOffset={4} className="isolate z-[70]">
          <PopoverPrimitive.Popup className="flex w-[min(28rem,calc(100vw-2rem))] flex-col rounded-lg border bg-popover p-2 text-popover-foreground shadow-md outline-none">
            <div className="mb-2 flex items-center gap-2 rounded-md border border-input px-2">
              <SearchIcon className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
              <input autoFocus value={q} onChange={(e) => setQ(e.target.value)} placeholder="搜索平台或账号" aria-label={`搜索${ariaLabel}`}
                className="h-7 min-w-0 flex-1 bg-transparent text-sm outline-none placeholder:text-muted-foreground" />
            </div>
            <div className="flex max-h-64 flex-col gap-1 overflow-y-auto" role="listbox" aria-label={ariaLabel}>
              {missing ? (
                <div className="flex items-center gap-2 rounded-md px-2 py-1.5 text-sm text-muted-foreground">
                  <span className="min-w-0 flex-1 truncate">{label}</span>
                  <span className="shrink-0 text-xs">已失效</span>
                </div>
              ) : null}
              {group("平台目标", platforms)}
              {group("账号目标", accounts)}
              {disabled.length ? (
                <div className="flex flex-col gap-0.5">
                  <div className="px-2 py-1 text-[11px] font-medium text-muted-foreground">已在当前阶段选择</div>
                  {disabled.map((option) => (
                    <div key={option.value} className="flex items-center gap-2 rounded-md px-2 py-1.5 text-sm text-muted-foreground/60">
                      <span className="min-w-0 flex-1 truncate">{option.label}</span>
                      <span className="text-xs">已选</span>
                    </div>
                  ))}
                </div>
              ) : null}
              {!platforms.length && !accounts.length && !disabled.length && !missing ? <p className="px-2 py-6 text-center text-sm text-muted-foreground">无匹配项</p> : null}
            </div>
          </PopoverPrimitive.Popup>
        </PopoverPrimitive.Positioner>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  )
}

function targetSummary(target: DraftTarget, platforms: TypeItem[], accounts: Account[], weighted: boolean, count: number, pct?: number) {
  const weight = weighted ? `，权重 ${target.weight || "?"}${pct !== undefined ? `（${pct}%）` : ""}` : ""
  if (!target.target_id) return "未配置目标"
  if (target.type === "platform") {
    const platform = platforms.find((item) => item.name === target.target_id)
    return platform ? `平台目标 ${platform.title}（${count} 个账号${weight}）` : `平台目标 ${target.target_id}（不存在${weight}）`
  }
  const account = accounts.find((item) => item.id === target.target_id)
  return account ? `账号目标 ${account.id}（${platformLabel(account.platform)}${weight}）` : `账号目标 ${target.target_id}（不存在${weight}）`
}

function RuleDialog({ draft: initial, rules, onOpenChange, platforms, accounts, onSaved, guard }: {
  draft: Draft
  rules: RoutingRule[]
  onOpenChange: (open: boolean) => void
  platforms: TypeItem[]
  accounts: Account[]
  onSaved: (res: RoutingRules) => void
  guard: ReturnType<typeof useGuard>
}) {
  const [d, setD] = React.useState<Draft>(initial)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const [showAdvanced, setShowAdvanced] = React.useState(initial.rebind_on !== "")
  const weighted = d.strategy === "weighted_round_robin"

  const platformOptions: TargetOption[] = React.useMemo(() => platforms.map((platform) => {
    const own = accounts.filter((account) => account.platform === platform.name)
    const total = own.length
    const available = own.filter(isAccountAvailable).length
    return {
      value: `platform:${platform.name}`,
      kind: "platform" as const,
      id: platform.name,
      label: `平台目标 · ${platform.title}`,
      search: `平台 ${platform.title} ${platform.name}`,
      note: total === 0 ? "0 个账号" : available === total ? `${total} 个账号` : `${available}/${total} 可用`,
    }
  }), [platforms, accounts])

  const accountOptions: TargetOption[] = React.useMemo(() => accounts.map((account) => {
    const status = accountStatus(account)
    return {
      value: `account:${account.id}`,
      kind: "account" as const,
      id: account.id,
      label: `账号目标 · ${account.id}（${platformLabel(account.platform)}）`,
      search: `账号 ${account.id} ${platformLabel(account.platform)}`,
      note: status || "可用",
    }
  }), [accounts])

  const allOptions = React.useMemo(() => [...platformOptions, ...accountOptions], [platformOptions, accountOptions])
  const targetCounts = effectiveTargetCounts(d.stages, accounts)

  const setStage = (stageIndex: number, fn: (stage: DraftStage) => DraftStage) =>
    setD((prev) => ({ ...prev, stages: prev.stages.map((stage, i) => i === stageIndex ? fn(stage) : stage) }))
  const setTarget = (stageIndex: number, targetIndex: number, patch: Partial<DraftTarget>) =>
    setStage(stageIndex, (stage) => ({ ...stage, targets: stage.targets.map((target, i) => i === targetIndex ? { ...target, ...patch } : target) }))
  const moveStage = (stageIndex: number, delta: number) => setD((prev) => {
    const to = stageIndex + delta
    if (to < 0 || to >= prev.stages.length) return prev
    const stages = [...prev.stages]
    ;[stages[stageIndex], stages[to]] = [stages[to], stages[stageIndex]]
    return { ...prev, stages }
  })
  const moveTarget = (stageIndex: number, targetIndex: number, delta: number) => setStage(stageIndex, (stage) => {
    const to = targetIndex + delta
    if (to < 0 || to >= stage.targets.length) return stage
    const targets = [...stage.targets]
    ;[targets[targetIndex], targets[to]] = [targets[to], targets[targetIndex]]
    return { ...stage, targets }
  })

  const trimmedPattern = d.pattern.trim()
  const badGlob = trimmedPattern !== "" && globRegex(trimmedPattern) === null
  const duplicate = trimmedPattern !== "" && rules.some((rule) => rule.id !== d.id && rule.pattern === trimmedPattern)
  const currentIndex = d.id ? rules.findIndex((rule) => rule.id === d.id) : -1
  const above = currentIndex >= 0 ? rules.slice(0, currentIndex) : rules
  const shadow = badGlob || duplicate ? null : shadowedBy(trimmedPattern, above)

  const save = async () => {
    if (busy) return
    setError("")
    const body = bodyOf(d)
    if (!body.pattern) { setError("请填写匹配模式"); return }
    if (badGlob) { setError("匹配模式写法不正确"); return }
    if (duplicate) { setError("已存在相同匹配模式的规则"); return }
    if (!body.stages.length || body.stages.some((stage) => !stage.targets.length)) { setError("每个路由阶段至少配置一个路由目标"); return }
    if (body.stages.some((stage) => stage.targets.some((target) => !target.target_id))) { setError("存在未选择的路由目标"); return }
    const seen = new Set<string>()
    for (const stage of body.stages) {
      for (const target of stage.targets) {
        const key = `${target.type}:${target.target_id}`
        if (seen.has(key)) { setError("该路由目标已在其他路由阶段出现"); return }
        seen.add(key)
      }
    }
    if (weighted && d.stages.some((stage) => stage.targets.some((target) => readWeight(target.weight) === null))) {
      setError("目标权重须为正整数")
      return
    }
    setBusy(true)
    try {
      const res = await guard(() => d.id ? api.updateRoutingRule(d.id, body) : api.addRoutingRule(body))
      toast.success("已保存")
      onSaved(res)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  const advancedSummary = d.rebind_on ? rebindLabel(d.rebind_on) : "系统默认"
  const preview = [
    `匹配 ${trimmedPattern || "未设置匹配模式"}`,
    ...d.stages.map((stage, index) => {
      const total = stage.targets.reduce((sum, target) => sum + (readWeight(target.weight) ?? 0), 0)
      const text = stage.targets.map((target, targetIndex) => targetSummary(target, platforms, accounts, weighted, targetCounts[index]?.[targetIndex] ?? 0,
        weighted && total > 0 ? Math.round(((readWeight(target.weight) ?? 0) / total) * 100) : undefined)).join("、")
      return `路由阶段 ${index + 1}：${text || "未配置目标"}`
    }),
    exhaustedLabel(d.on_exhausted),
  ].join(" → ")

  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(90svh,52rem)] flex-col gap-0 p-0 sm:max-w-3xl">
        <DialogHeader className="border-b p-4">
          <DialogTitle>{d.id ? "编辑路由规则" : "新建路由规则"}</DialogTitle>
          <div className="rounded-lg border bg-muted/30 px-3 py-2 text-sm leading-relaxed" data-slot="rule-preview">
            <span className="text-xs text-muted-foreground">规则预览：</span>{preview}
          </div>
        </DialogHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto p-4">
          <section className="flex flex-col gap-3">
            <div className="flex items-center justify-between gap-2">
              <h3 className="text-sm font-medium">匹配条件</h3>
              <label className="flex w-fit cursor-pointer items-center gap-2 text-sm">
                <Switch checked={d.enabled} onCheckedChange={(value) => setD((prev) => ({ ...prev, enabled: value }))} aria-label="启用这条规则" />
                启用规则
              </label>
            </div>
            <div className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_minmax(12rem,0.7fr)]">
              <Field>
                <FieldLabel htmlFor="routing-pattern">模型匹配模式</FieldLabel>
                <Input id="routing-pattern" className="font-mono" placeholder="deepseek-* 或 *" value={d.pattern}
                  onChange={(e) => setD((prev) => ({ ...prev, pattern: e.target.value }))} />
                <FieldDescription>支持精确名称或通配符；<code>*</code> 表示匹配全部模型</FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="routing-note">规则备注</FieldLabel>
                <Input id="routing-note" placeholder="可选" value={d.note}
                  onChange={(e) => setD((prev) => ({ ...prev, note: e.target.value }))} />
              </Field>
            </div>
            <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              <span>常用模式：</span>
              {[
                { label: "全部 *", value: "*" },
                { label: "deepseek-*", value: "deepseek-*" },
                { label: "claude-*", value: "claude-*" },
                { label: "gpt-*", value: "gpt-*" },
                { label: "gemini-*", value: "gemini-*" },
              ].map((item) => (
                <Button key={item.value} type="button" variant="outline" size="xs" onClick={() => setD((prev) => ({ ...prev, pattern: item.value }))}>{item.label}</Button>
              ))}
            </div>
            {badGlob ? <p className="text-xs text-destructive">匹配模式写法不正确</p> : null}
            {duplicate ? <p className="text-xs text-destructive">已存在相同匹配模式的规则</p> : null}
            {shadow ? <p className="text-xs text-amber-700 dark:text-amber-400">会被前序规则 <code className="font-mono">{shadow.pattern}</code> 覆盖，保存后不会匹配</p> : null}
          </section>

          <section className="flex flex-col gap-3">
            <h3 className="text-sm font-medium">路由阶段</h3>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field>
                <FieldLabel>选择策略</FieldLabel>
                <Select value={d.strategy || "default"} items={strategyItems}
                  onValueChange={(value) => setD((prev) => ({ ...prev, strategy: (value === "default" ? "" : value) as RoutingStrategy }))}>
                  <SelectTrigger className="w-full" aria-label="选择策略"><SelectValue>{(value) => optionLabel(strategyItems, value, "系统默认")}</SelectValue></SelectTrigger>
                  <SelectContent>
                    {strategyItems.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                  </SelectContent>
                </Select>
              </Field>
              <Field>
                <FieldLabel>耗尽处理</FieldLabel>
                <Select value={d.on_exhausted} items={exhaustedItems}
                  onValueChange={(value) => setD((prev) => ({ ...prev, on_exhausted: value as OnExhausted }))}>
                  <SelectTrigger className="w-full" aria-label="耗尽处理"><SelectValue>{(value) => optionLabel(exhaustedItems, value, "返回错误")}</SelectValue></SelectTrigger>
                  <SelectContent>
                    {exhaustedItems.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                  </SelectContent>
                </Select>
              </Field>
            </div>
            {d.stages.map((stage, stageIndex) => {
              const title = `阶段 ${stageIndex + 1}`
              const totalWeight = stage.targets.reduce((sum, target) => sum + (readWeight(target.weight) ?? 0), 0)
              const selectedInStage = new Set(stage.targets.map((target) => `${target.type}:${target.target_id}`).filter((value) => !value.endsWith(":")))
              return (
                <React.Fragment key={stageIndex}>
                  {stageIndex > 0 ? (
                    <div className="flex items-center gap-1 pl-2 text-[11px] text-muted-foreground">
                      <ChevronDownIcon className="size-3" />无可用账号时进入下一阶段
                    </div>
                  ) : null}
                  <section className="flex flex-col gap-3 rounded-lg border p-3" data-stage-index={stageIndex}>
                    <div className="flex flex-wrap items-center justify-between gap-2">
                      <h4 className="text-sm font-medium">{title}</h4>
                      <div className="flex items-center gap-1">
                        <Button type="button" variant="ghost" size="icon-sm" disabled={stageIndex === 0} aria-label={`${title} 上移`} onClick={() => moveStage(stageIndex, -1)}><ChevronUpIcon /></Button>
                        <Button type="button" variant="ghost" size="icon-sm" disabled={stageIndex === d.stages.length - 1} aria-label={`${title} 下移`} onClick={() => moveStage(stageIndex, 1)}><ChevronDownIcon /></Button>
                        <Button type="button" variant="ghost" size="icon-sm" disabled={d.stages.length <= 1} aria-label={`删除${title}`}
                          onClick={() => setD((prev) => ({ ...prev, stages: prev.stages.filter((_, i) => i !== stageIndex) }))}><Trash2Icon /></Button>
                      </div>
                    </div>
                    <div className="flex flex-col gap-2">
                      {stage.targets.map((target, targetIndex) => {
                        const currentValue = `${target.type}:${target.target_id}`
                        const options = allOptions.map((option) => ({ ...option, disabled: option.value !== currentValue && selectedInStage.has(option.value) }))
                        const count = targetCounts[stageIndex]?.[targetIndex] ?? 0
                        const pct = weighted && totalWeight > 0 ? Math.round(((readWeight(target.weight) ?? 0) / totalWeight) * 100) : undefined
                        let warning = ""
                        if (target.target_id && count === 0) {
                          const exists = target.type === "platform" ? accounts.some((account) => account.platform === target.target_id) : accounts.some((account) => account.id === target.target_id)
                          if (!exists) warning = target.type === "platform" ? "该平台暂无账号" : "账号不存在"
                          else {
                            const owner = targetClaimedBy(d.stages, accounts, stageIndex, targetIndex)
                            if (owner) warning = owner.stage < stageIndex ? `已归属路由阶段 ${owner.stage + 1} 的路由目标` : "已归属当前阶段更靠前、且按顺序或轮询先生效的路由目标"
                            else warning = "该目标当前没有可用账号"
                          }
                        }
                        return (
                          <div key={targetIndex} className="flex flex-col gap-1.5">
                            <div className="flex flex-col gap-2 rounded-md bg-muted/30 p-2 sm:flex-row sm:items-center">
                              <div className="flex min-w-0 flex-1 items-center gap-1">
                                <TargetPicker options={options} value={target.target_id ? currentValue : ""} ariaLabel={`${title} 目标 ${targetIndex + 1}`} placeholder="选择路由目标"
                                  onSelect={(option) => setTarget(stageIndex, targetIndex, { type: option.kind, target_id: option.id })} />
                              </div>
                              {weighted ? (
                                <label className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground">
                                  权重
                                  <Input className="h-8 w-20 text-xs" type="number" min={1} max={maxWeight} step={1} aria-label={`${title} 目标 ${targetIndex + 1} 权重`}
                                    value={target.weight} onChange={(e) => setTarget(stageIndex, targetIndex, { weight: e.target.value })} />
                                  {pct !== undefined ? <span className="w-9 text-right tabular-nums">{pct}%</span> : null}
                                </label>
                              ) : null}
                              <div className="flex shrink-0 items-center gap-0.5 self-end sm:self-auto">
                                {stage.targets.length > 1 ? (
                                  <>
                                    <Button type="button" variant="ghost" size="icon-xs" disabled={targetIndex === 0} aria-label={`${title} 目标 ${targetIndex + 1} 上移`} onClick={() => moveTarget(stageIndex, targetIndex, -1)}><ChevronUpIcon /></Button>
                                    <Button type="button" variant="ghost" size="icon-xs" disabled={targetIndex === stage.targets.length - 1} aria-label={`${title} 目标 ${targetIndex + 1} 下移`} onClick={() => moveTarget(stageIndex, targetIndex, 1)}><ChevronDownIcon /></Button>
                                  </>
                                ) : null}
                                <Button type="button" variant="ghost" size="icon-sm" aria-label={`删除${title} 目标 ${targetIndex + 1}`} disabled={stage.targets.length <= 1}
                                  onClick={() => setStage(stageIndex, (current) => ({ ...current, targets: current.targets.filter((_, i) => i !== targetIndex) }))}><Trash2Icon /></Button>
                              </div>
                            </div>
                            {warning ? <p className="pl-1 text-xs text-amber-700 dark:text-amber-400">{warning}</p> : null}
                          </div>
                        )
                      })}
                    </div>
                    <Button type="button" variant="outline" size="sm" className="w-fit" onClick={() => setStage(stageIndex, (current) => ({
                      targets: [...current.targets, makeTarget(current.targets[0]?.type ?? (platforms.length ? "platform" : "account"))],
                    }))}><PlusIcon data-icon="inline-start" />添加路由目标</Button>
                  </section>
                </React.Fragment>
              )
            })}
            <Button type="button" variant="outline" size="sm" className="w-fit"
              onClick={() => setD((prev) => ({ ...prev, stages: [...prev.stages, makeStage(platforms)] }))}><PlusIcon data-icon="inline-start" />添加路由阶段</Button>
          </section>

          <div className="rounded-lg border">
            <button type="button" className="flex w-full items-center justify-between gap-3 p-3 text-left hover:bg-muted/30"
              aria-expanded={showAdvanced} onClick={() => setShowAdvanced((value) => !value)}>
              <span className="flex min-w-0 items-center gap-2">
                <span className="text-sm font-medium">高级设置</span>
                <span className="truncate text-xs text-muted-foreground">会话改绑：{advancedSummary}</span>
              </span>
              <ChevronDownIcon className={cn("size-4 shrink-0 text-muted-foreground transition-transform", showAdvanced && "rotate-180")} />
            </button>
            {showAdvanced ? (
              <div className="border-t p-3">
                <Field>
                  <FieldLabel>会话改绑</FieldLabel>
                  <Select value={d.rebind_on || "default"} items={rebindItems}
                    onValueChange={(value) => setD((prev) => ({ ...prev, rebind_on: (value === "default" ? "" : value) as RebindOn }))}>
                    <SelectTrigger className="w-full sm:w-72" aria-label="会话改绑条件"><SelectValue>{(value) => optionLabel(rebindItems, value, "系统默认")}</SelectValue></SelectTrigger>
                    <SelectContent>
                      {rebindItems.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                    </SelectContent>
                  </Select>
                  {rebindHint(d.rebind_on) ? <FieldDescription>{rebindHint(d.rebind_on)}</FieldDescription> : null}
                </Field>
              </div>
            ) : null}
          </div>
          {error ? <p role="alert" className="text-sm break-words text-destructive">{error}</p> : null}
        </div>
        <DialogFooter className="border-t p-4">
          <Button variant="outline" onClick={() => onOpenChange(false)} disabled={busy}>取消</Button>
          <Button onClick={() => void save()} disabled={busy}>{busy ? <Spinner data-icon="inline-start" /> : null}保存规则</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
