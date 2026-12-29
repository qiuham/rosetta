import * as React from "react"
import { ChevronDownIcon, ChevronUpIcon, PlusIcon, RouteIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/confirm-dialog"
import { PageHeader } from "@/components/page-header"
import { PlatformTag } from "@/components/platform-tag"
import { EmptyState, LoadError } from "@/components/states"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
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
  type RoutingSimulation,
  type RoutingStrategy,
  type RoutingTargetType,
  type TypeItem,
} from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { platformLabel, setTypes, useTypes } from "@/lib/vendor"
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

function makeTarget(type: RoutingTargetType, platforms: TypeItem[], accounts: Account[]): DraftTarget {
  return {
    type,
    target_id: type === "account" ? accounts[0]?.id ?? "" : platforms[0]?.name ?? "",
    weight: "1",
    savedWeight: 1,
  }
}

function makeStage(platforms: TypeItem[], accounts: Account[], type?: RoutingTargetType): DraftStage {
  const targetType = type ?? (accounts.length ? "account" : "platform")
  return { targets: [makeTarget(targetType, platforms, accounts)] }
}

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

function blankDraft(platforms: TypeItem[], accounts: Account[]): Draft {
  return {
    pattern: "",
    enabled: true,
    stages: [makeStage(platforms, accounts)],
    strategy: "",
    rebind_on: "",
    on_exhausted: "stop",
    note: "",
  }
}

function patternKind(pattern: string) {
  if (pattern === "*") return "默认"
  if (/[*?[\\]/.test(pattern)) return "通配"
  return "精确"
}

function strategyLabel(strategy: RoutingStrategy) {
  switch (strategy) {
    case "round_robin": return "等权轮转"
    case "weighted_round_robin": return "加权轮转"
    case "fill_first": return "固定优先"
    default: return "继承全局默认"
  }
}

function rebindLabel(rebind: RebindOn) {
  switch (rebind) {
    case "any": return "换号成功即改绑"
    case "quota": return "额度、鉴权等失败才改绑"
    case "never": return "已绑定会话不换号"
    default: return "继承全局默认"
  }
}

function exhaustedLabel(value: OnExhausted) {
  return value === "fallback_all" ? "兜底其余可用账号" : "报错"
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

/** 网关 → 路由：按用户指定的顺序匹配模型，再在命中规则的阶段和目标里选号。 */
export function RoutingPage() {
  const guard = useGuard()
  const rules = useLoad(api.routingRules)
  const types = useLoad(api.types)
  const accounts = useLoad(api.accounts)
  useTypes()
  const [editing, setEditing] = React.useState<Draft | null>(null)
  const [deleting, setDeleting] = React.useState<RoutingRule | null>(null)
  const [reordering, setReordering] = React.useState(false)
  const [busyRule, setBusyRule] = React.useState<number | null>(null)
  const [model, setModel] = React.useState("")
  const [clientChoice, setClientChoice] = React.useState("")
  const [effort, setEffort] = React.useState("")
  const [sim, setSim] = React.useState<RoutingSimulation | null>(null)
  const [simError, setSimError] = React.useState("")
  const [simming, setSimming] = React.useState(false)
  const simSeq = React.useRef(0)
  const invalidateSim = () => { simSeq.current++; setSim(null); setSimError(""); setSimming(false) }

  const list = React.useMemo(
    () => [...(rules.data?.rules ?? [])].sort((a, b) => a.position - b.position || a.id - b.id),
    [rules.data],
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

  const accountLabel = (id: string) => {
    const account = accts.find((a) => a.id === id)
    return account ? `${account.id} · ${platformLabel(account.platform)}` : `${id}（不存在）`
  }

  const toggleEnabled = async (rule: RoutingRule, enabled: boolean) => {
    if (busyRule !== null) return
    setBusyRule(rule.id)
    try {
      await guard(() => api.updateRoutingRule(rule.id, bodyOf({ ...draftOf(rule), enabled })))
      rules.reload()
      invalidateSim()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally {
      setBusyRule(null)
    }
  }

  const moveRule = async (index: number, delta: number) => {
    const to = index + delta
    if (reordering || to < 0 || to >= list.length) return
    const ids = list.map((r) => r.id)
    ;[ids[index], ids[to]] = [ids[to], ids[index]]
    setReordering(true)
    try {
      await guard(() => api.reorderRoutingRules(ids))
      rules.reload()
      invalidateSim()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    } finally {
      setReordering(false)
    }
  }

  const simulate = async () => {
    if (!model.trim() || !client || simming) return
    const seq = ++simSeq.current
    setSimming(true)
    setSimError("")
    const input: RoutingInput = { model: model.trim(), client, reasoning_effort: effort }
    try {
      const res = await guard(() => api.simulateRouting(input))
      if (seq === simSeq.current) setSim(res)
    } catch (err) {
      if (seq === simSeq.current) { setSim(null); setSimError(err instanceof Error ? err.message : String(err)) }
    } finally {
      if (seq === simSeq.current) setSimming(false)
    }
  }

  const openNew = () => setEditing(blankDraft(platforms, accts))

  return (
    <>
      <PageHeader
        title="路由"
        description="按列表顺序匹配，第一条符合条件的启用规则生效；前一阶段不可用再试下一阶段。"
        actions={<Button size="sm" onClick={openNew} disabled={types.loading || accounts.loading}><PlusIcon data-icon="inline-start" />新建规则</Button>}
      />
      {rules.error ? <LoadError message={rules.error} onRetry={rules.reload} /> : null}
      {types.error ? <LoadError message={types.error} onRetry={types.reload} /> : null}
      {accounts.error ? <LoadError message={accounts.error} onRetry={accounts.reload} /> : null}

      <Card>
        <CardHeader>
          <CardTitle>路由模拟</CardTitle>
          <CardDescription>选择客户端并输入模型名，查看命中规则、首选账号和完整候选顺序；模拟不会推进轮转或占用并发。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <form className="grid gap-3 md:grid-cols-[minmax(0,1fr)_minmax(10rem,0.6fr)_minmax(9rem,0.5fr)_auto] md:items-end" onSubmit={(e) => { e.preventDefault(); void simulate() }}>
            <Field>
              <FieldLabel htmlFor="routing-sim-model">模型</FieldLabel>
              <Input id="routing-sim-model" className="font-mono" placeholder="deepseek-v4 或 gpt-6.1-sol" value={model}
                onChange={(e) => { invalidateSim(); setModel(e.target.value) }} aria-label="模拟的模型名" />
            </Field>
            <Field>
              <FieldLabel>客户端</FieldLabel>
              <Select value={client} onValueChange={(value) => { invalidateSim(); setClientChoice(String(value ?? "")) }}>
                <SelectTrigger className="w-full" aria-label="模拟客户端"><SelectValue placeholder="选择客户端" /></SelectTrigger>
                <SelectContent>
                  {clients.map((item) => <SelectItem key={item.name} value={item.name}>{item.title}</SelectItem>)}
                </SelectContent>
              </Select>
            </Field>
            <Field>
              <FieldLabel>思考档位</FieldLabel>
              <Select value={effort || "default"} onValueChange={(value) => { invalidateSim(); setEffort(value === "default" ? "" : String(value ?? "")) }}>
                <SelectTrigger className="w-full" aria-label="模拟思考档位"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="default">客户端默认</SelectItem>
                  {["minimal", "low", "medium", "high", "xhigh", "max"].map((value) => <SelectItem key={value} value={value}>{value}</SelectItem>)}
                </SelectContent>
              </Select>
            </Field>
            <Button size="sm" type="submit" className="w-full md:w-auto" disabled={!model.trim() || !client || simming}>
              {simming ? <Spinner data-icon="inline-start" /> : null}模拟
            </Button>
          </form>
          {!types.loading && !clients.length && !types.error ? <p className="text-sm text-muted-foreground">没有可模拟的客户端入口。</p> : null}
          {simError ? <p role="alert" className="text-sm text-destructive">{simError}</p> : null}
          {sim ? <SimulationResult simulation={sim} clientTitle={clients.find((item) => item.name === sim.client)?.title ?? sim.client} /> : null}
        </CardContent>
      </Card>

      {!list.length && !rules.loading ? (
        <EmptyState title="还没有路由规则" icon={<RouteIcon />}
          action={<Button size="sm" onClick={openNew} disabled={types.loading || accounts.loading}><PlusIcon data-icon="inline-start" />新建规则</Button>}>
          未命中任何规则时使用默认账号计划。
        </EmptyState>
      ) : null}

      <div className="grid gap-4">
        {list.map((rule, index) => {
          const shadow = rule.enabled && rule.shadowed_by
            ? list.find((item) => item.id === rule.shadowed_by)
            : undefined
          return (
            <Card key={rule.id} data-rule={rule.id} className={cn(!rule.enabled && "opacity-70")}>
              <CardHeader>
                <div className="flex flex-col gap-3 sm:flex-row sm:items-start sm:justify-between">
                  <div className="flex min-w-0 flex-col gap-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <Badge variant="outline">顺序 {index + 1}</Badge>
                      <CardTitle className="break-all font-mono text-base">{rule.pattern}</CardTitle>
                      <Badge variant="outline">{patternKind(rule.pattern)}</Badge>
                      {!rule.enabled ? <Badge variant="secondary">已停用</Badge> : null}
                      {shadow ? <Badge variant="secondary" className="text-amber-700 dark:text-amber-400">已被遮挡</Badge> : null}
                    </div>
                    {rule.note ? <CardDescription>{rule.note}</CardDescription> : null}
                  </div>
                  <div className="flex shrink-0 flex-wrap items-center gap-1">
                    <Button variant="ghost" size="icon-sm" disabled={reordering || index === 0} title="上移"
                      aria-label={`上移规则 ${rule.pattern}`} onClick={() => void moveRule(index, -1)}><ChevronUpIcon /></Button>
                    <Button variant="ghost" size="icon-sm" disabled={reordering || index === list.length - 1} title="下移"
                      aria-label={`下移规则 ${rule.pattern}`} onClick={() => void moveRule(index, 1)}><ChevronDownIcon /></Button>
                    <Switch checked={rule.enabled} disabled={busyRule === rule.id} onCheckedChange={(value) => void toggleEnabled(rule, value)}
                      aria-label={`启用规则 ${rule.pattern}`} />
                    <Button variant="outline" size="sm" onClick={() => setEditing(draftOf(rule))}>编辑</Button>
                    <Button variant="ghost" size="icon-sm" aria-label={`删除规则 ${rule.pattern}`} onClick={() => setDeleting(rule)}><Trash2Icon /></Button>
                  </div>
                </div>
              </CardHeader>
              <CardContent className="flex flex-col gap-3">
                {shadow ? (
                  <p className="rounded-md bg-amber-500/10 px-3 py-2 text-xs text-amber-700 dark:text-amber-400" data-shadowed-by={rule.shadowed_by}>
                    被上方规则 <code className="font-mono font-medium">{shadow.pattern}</code> 遮挡，这条规则不会命中。
                  </p>
                ) : null}
                <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
                  <span>策略：{strategyLabel(rule.strategy)}</span>
                  <span>改绑：{rebindLabel(rule.rebind_on)}</span>
                  <span>候选用完：{exhaustedLabel(rule.on_exhausted)}</span>
                </div>
                <div className="flex flex-col gap-2">
                  {rule.stages.map((stage, stageIndex) => (
                    <div key={stageIndex} className="flex flex-col gap-2 rounded-lg border p-3 sm:flex-row sm:flex-wrap sm:items-center">
                      <Badge variant="secondary" className="w-fit shrink-0">第 {stageIndex + 1} 优先</Badge>
                      <div className="flex min-w-0 flex-1 flex-wrap gap-2">
                        {stage.targets.map((target, targetIndex) => (
                          <span key={`${target.type}-${target.target_id}-${targetIndex}`} className="flex max-w-full flex-wrap items-center gap-1.5 rounded-md border bg-background px-2 py-1 text-xs">
                            <span className="text-muted-foreground">{target.type === "platform" ? "平台" : "账号"}</span>
                            {target.type === "platform"
                              ? <PlatformTag platform={target.target_id} />
                              : <><span className="break-all font-mono">{accountLabel(target.target_id)}</span></>}
                            {rule.strategy === "weighted_round_robin" ? <span className="text-muted-foreground">权重 {target.weight}</span> : null}
                          </span>
                        ))}
                      </div>
                    </div>
                  ))}
                  {!rule.stages.length || rule.stages.some((stage) => !stage.targets.length)
                    ? <p className="text-xs text-destructive">存在没有目标的阶段，请编辑规则。</p>
                    : null}
                </div>
              </CardContent>
            </Card>
          )
        })}
      </div>

      {editing ? (
        <RuleDialog key={editing.id ?? "new"} draft={editing} onOpenChange={(open) => { if (!open) setEditing(null) }}
          platforms={platforms} accounts={accts} onSaved={() => { rules.reload(); setEditing(null); invalidateSim() }} guard={guard} />
      ) : null}

      <ConfirmDialog open={deleting !== null} onOpenChange={(open) => { if (!open) setDeleting(null) }}
        title={`删除路由规则 ${deleting?.pattern ?? ""}？`} confirmText="删除"
        description="删除后，原本匹配它的模型会继续匹配后面的启用规则；没有命中时使用默认账号计划。"
        onConfirm={async () => {
          await guard(() => api.deleteRoutingRule(deleting!.id))
          rules.reload()
          invalidateSim()
          toast.success("已删除")
        }} />
    </>
  )
}

function SimulationResult({ simulation: sim, clientTitle }: { simulation: RoutingSimulation; clientTitle: string }) {
  return (
    <div className="flex flex-col gap-4 rounded-lg border p-3" data-slot="routing-sim-result">
      <dl className="grid gap-3 text-sm sm:grid-cols-2 lg:grid-cols-3">
        <div className="min-w-0">
          <dt className="text-xs text-muted-foreground">路由键</dt>
          <dd className="mt-1 break-all font-mono text-xs" data-slot="routing-route-key">{sim.route_key || "-"}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-xs text-muted-foreground">客户端</dt>
          <dd className="mt-1">{clientTitle || sim.client || "-"}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-xs text-muted-foreground">首选（占用并发前）</dt>
          <dd className="mt-1 break-all font-mono text-xs" data-slot="routing-next">{sim.next || "无"}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-xs text-muted-foreground">命中规则</dt>
          <dd className="mt-1 flex flex-wrap items-center gap-2">
            {sim.rule_id
              ? <><code className="break-all rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{sim.rule_pattern}</code><Badge variant="outline">{patternKind(sim.rule_pattern)}</Badge></>
              : <span>未命中，使用默认计划</span>}
          </dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">生效策略</dt>
          <dd className="mt-1" data-slot="routing-effective-strategy">{strategyLabel(sim.strategy)}</dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">改绑 / 候选用完</dt>
          <dd className="mt-1 text-xs">{rebindLabel(sim.rebind_on)}；{exhaustedLabel(sim.on_exhausted)}</dd>
        </div>
      </dl>
      {sim.warnings.length ? (
        <div className="flex flex-col gap-1 rounded-md bg-amber-500/10 px-3 py-2" data-slot="routing-sim-warnings">
          {sim.warnings.map((warning, index) => <p key={`${index}-${warning}`} className="text-xs text-amber-700 dark:text-amber-400">{warning}</p>)}
        </div>
      ) : null}
      <div className="flex flex-col gap-2">
        <h3 className="text-sm font-medium">候选账号（按尝试顺序）</h3>
        {sim.candidates.length ? sim.candidates.map((candidate, index) => {
          const target = candidate.target
          return (
            <div key={`${candidate.stage}-${candidate.account}-${index}`} data-candidate={candidate.account} data-stage={candidate.stage}
              className={cn("flex flex-col gap-2 rounded-md border bg-muted/30 px-3 py-2 text-xs", candidate.account === sim.next && "border-primary/40")}>
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant="outline">第 {candidate.stage + 1} 优先</Badge>
                <span className="break-all font-mono font-medium">{candidate.account}</span>
                <PlatformTag platform={candidate.platform} />
                {candidate.account === sim.next ? <Badge variant="secondary">首选</Badge> : null}
                <span className={cn("font-medium sm:ml-auto", candidate.available ? "text-emerald-600 dark:text-emerald-400" : "text-destructive")}>
                  {candidate.available ? "可用" : "不可用"}
                </span>
              </div>
              <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground">
                {target
                  ? <><span>目标：{target.type === "platform" ? "平台" : "账号"} {target.target_id}</span><span>权重 {target.weight}</span></>
                  : <span>默认计划或兜底目标</span>}
                {candidate.upstream_model ? <span className="break-all">上游模型：<code className="font-mono text-foreground">{candidate.upstream_model}</code></span> : null}
              </div>
              {!candidate.available && candidate.reason ? <p className="text-destructive">跳过原因：{candidate.reason}</p> : null}
            </div>
          )
        }) : <p className="text-xs text-muted-foreground">没有候选账号。</p>}
      </div>
    </div>
  )
}

function RuleDialog({ draft: initial, onOpenChange, platforms, accounts, onSaved, guard }: {
  draft: Draft
  onOpenChange: (open: boolean) => void
  platforms: TypeItem[]
  accounts: Account[]
  onSaved: () => void
  guard: ReturnType<typeof useGuard>
}) {
  const [d, setD] = React.useState<Draft>(initial)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const weighted = d.strategy === "weighted_round_robin"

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

  const save = async () => {
    if (busy) return
    setError("")
    const body = bodyOf(d)
    if (!body.pattern) { setError("请填写模型匹配模式"); return }
    if (!body.stages.length || body.stages.some((stage) => !stage.targets.length)) { setError("至少要有第 1 优先，每个阶段至少一个目标"); return }
    if (body.stages.some((stage) => stage.targets.some((target) => !target.target_id))) { setError("每个目标都要选平台或账号"); return }
    if (weighted && d.stages.some((stage) => stage.targets.some((target) => readWeight(target.weight) === null))) {
      setError("权重必须是 1 到 4294967295 的整数")
      return
    }
    setBusy(true)
    try {
      await guard(() => d.id ? api.updateRoutingRule(d.id, body) : api.addRoutingRule(body))
      toast.success("已保存")
      onSaved()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }

  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(90svh,52rem)] flex-col gap-0 p-0 sm:max-w-3xl">
        <DialogHeader className="border-b p-4">
          <DialogTitle>{d.id ? "编辑路由规则" : "新建路由规则"}</DialogTitle>
          <DialogDescription>模型模式支持精确名或通配（例 deepseek-*）。规则按页面顺序匹配，不会因为没有可用账号改去匹配后面的规则。</DialogDescription>
        </DialogHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto p-4">
          <div className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_minmax(12rem,0.7fr)]">
            <Field>
              <FieldLabel htmlFor="routing-pattern">模型匹配模式</FieldLabel>
              <Input id="routing-pattern" className="font-mono" placeholder="deepseek-* 或 *" value={d.pattern}
                onChange={(e) => setD((prev) => ({ ...prev, pattern: e.target.value }))} />
            </Field>
            <Field>
              <FieldLabel htmlFor="routing-note">备注</FieldLabel>
              <Input id="routing-note" value={d.note} onChange={(e) => setD((prev) => ({ ...prev, note: e.target.value }))} />
            </Field>
          </div>
          <label className="flex w-fit cursor-pointer items-center gap-2 text-sm">
            <Switch checked={d.enabled} onCheckedChange={(value) => setD((prev) => ({ ...prev, enabled: value }))} aria-label="启用这条规则" />
            启用这条规则
          </label>

          <div className="grid gap-4 sm:grid-cols-3">
            <Field>
              <FieldLabel>选择策略</FieldLabel>
              <Select value={d.strategy || "inherit"} onValueChange={(value) => setD((prev) => ({ ...prev, strategy: (value === "inherit" ? "" : value) as RoutingStrategy }))}>
                <SelectTrigger className="w-full" aria-label="路由策略"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="inherit">继承默认</SelectItem>
                  <SelectItem value="round_robin">等权轮转</SelectItem>
                  <SelectItem value="weighted_round_robin">加权轮转</SelectItem>
                  <SelectItem value="fill_first">固定优先</SelectItem>
                </SelectContent>
              </Select>
              <FieldDescription>{d.strategy ? strategyLabel(d.strategy) : "使用全局默认设置。"}{weighted ? "按下方正整数权重平滑轮转。" : "权重只在加权轮转时使用。"}</FieldDescription>
            </Field>
            <Field>
              <FieldLabel>会话改绑</FieldLabel>
              <Select value={d.rebind_on || "inherit"} onValueChange={(value) => setD((prev) => ({ ...prev, rebind_on: (value === "inherit" ? "" : value) as RebindOn }))}>
                <SelectTrigger className="w-full" aria-label="会话改绑条件"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="inherit">继承默认</SelectItem>
                  <SelectItem value="any">换号成功即改绑</SelectItem>
                  <SelectItem value="quota">额度、鉴权等失败才改绑</SelectItem>
                  <SelectItem value="never">已绑定会话不换号</SelectItem>
                </SelectContent>
              </Select>
              <FieldDescription>{d.rebind_on ? rebindLabel(d.rebind_on) : "使用全局默认设置。"}</FieldDescription>
            </Field>
            <Field>
              <FieldLabel>候选用完后</FieldLabel>
              <Select value={d.on_exhausted} onValueChange={(value) => setD((prev) => ({ ...prev, on_exhausted: value as OnExhausted }))}>
                <SelectTrigger className="w-full" aria-label="候选用完后的做法"><SelectValue /></SelectTrigger>
                <SelectContent>
                  <SelectItem value="stop">报错</SelectItem>
                  <SelectItem value="fallback_all">兜底其余可用账号</SelectItem>
                </SelectContent>
              </Select>
              <FieldDescription>{d.on_exhausted === "stop" ? "所有阶段都不可用时直接报错。" : "所有阶段都不可用时，再试规则没有点到的其余账号。"}</FieldDescription>
            </Field>
          </div>

          <div className="flex flex-col gap-3">
            <div>
              <h3 className="text-sm font-medium">阶段与渠道组</h3>
              <p className="mt-1 text-xs text-muted-foreground">第 1 优先先用；全部不可用才进入第 2 优先。每阶段可加多个平台或账号目标。</p>
            </div>
            {d.stages.map((stage, stageIndex) => {
              const title = `第 ${stageIndex + 1} 优先`
              return (
                <section key={stageIndex} className="flex flex-col gap-3 rounded-lg border p-3" data-stage-index={stageIndex}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <h4 className="text-sm font-medium">{title}</h4>
                    <div className="flex items-center gap-1">
                      <Button type="button" variant="ghost" size="icon-sm" disabled={stageIndex === 0} aria-label={`${title}上移`} onClick={() => moveStage(stageIndex, -1)}><ChevronUpIcon /></Button>
                      <Button type="button" variant="ghost" size="icon-sm" disabled={stageIndex === d.stages.length - 1} aria-label={`${title}下移`} onClick={() => moveStage(stageIndex, 1)}><ChevronDownIcon /></Button>
                      <Button type="button" variant="ghost" size="icon-sm" disabled={d.stages.length <= 1} aria-label={`删除${title}`}
                        onClick={() => setD((prev) => ({ ...prev, stages: prev.stages.filter((_, i) => i !== stageIndex) }))}><Trash2Icon /></Button>
                    </div>
                  </div>
                  <div className="flex flex-col gap-2">
                    {stage.targets.map((target, targetIndex) => {
                      const options = target.type === "platform"
                        ? platforms.map((platform) => ({ value: platform.name, label: platform.title }))
                        : accounts.map((account) => ({ value: account.id, label: `${account.id} · ${platformLabel(account.platform)}` }))
                      if (target.target_id && !options.some((option) => option.value === target.target_id)) {
                        options.push({ value: target.target_id, label: `${target.target_id}（不存在）` })
                      }
                      return (
                        <div key={targetIndex} data-target-index={targetIndex} className={cn(
                          "grid grid-cols-[minmax(0,1fr)_auto] gap-2 rounded-md bg-muted/30 p-2 sm:items-center",
                          weighted ? "sm:grid-cols-[6rem_minmax(0,1fr)_6rem_auto]" : "sm:grid-cols-[6rem_minmax(0,1fr)_auto]",
                        )}>
                          <Select value={target.type} onValueChange={(value) => {
                            const type = String(value) as RoutingTargetType
                            setTarget(stageIndex, targetIndex, { type, target_id: type === "platform" ? platforms[0]?.name ?? "" : accounts[0]?.id ?? "" })
                          }}>
                            <SelectTrigger className="w-full" aria-label={`${title}目标 ${targetIndex + 1} 类型`}><SelectValue /></SelectTrigger>
                            <SelectContent>
                              <SelectItem value="platform">平台</SelectItem>
                              <SelectItem value="account">账号</SelectItem>
                            </SelectContent>
                          </Select>
                          <Select value={target.target_id} onValueChange={(value) => setTarget(stageIndex, targetIndex, { target_id: String(value ?? "") })}>
                            <SelectTrigger className="col-start-1 w-full sm:col-start-auto" aria-label={`${title}目标 ${targetIndex + 1}`}><SelectValue placeholder="请选择" /></SelectTrigger>
                            <SelectContent>{options.map((option) => <SelectItem key={option.value} value={option.value}>{option.label}</SelectItem>)}</SelectContent>
                          </Select>
                          {weighted ? (
                            <Input className="col-start-1 w-full sm:col-start-auto sm:w-24" type="number" min={1} max={maxWeight} step={1} aria-label={`${title}目标 ${targetIndex + 1} 权重`} title="权重"
                              value={target.weight} onChange={(e) => setTarget(stageIndex, targetIndex, { weight: e.target.value })} />
                          ) : null}
                          <Button type="button" variant="ghost" size="icon-sm" className="col-start-2 row-start-1 self-center sm:col-start-auto sm:row-start-auto" aria-label={`删除${title}目标 ${targetIndex + 1}`}
                            disabled={stage.targets.length <= 1}
                            onClick={() => setStage(stageIndex, (current) => ({ ...current, targets: current.targets.filter((_, i) => i !== targetIndex) }))}><Trash2Icon /></Button>
                        </div>
                      )
                    })}
                  </div>
                  <Button type="button" variant="outline" size="sm" className="w-fit" onClick={() => setStage(stageIndex, (current) => ({
                    targets: [...current.targets, makeTarget(current.targets[0]?.type ?? (accounts.length ? "account" : "platform"), platforms, accounts)],
                  }))}><PlusIcon data-icon="inline-start" />添加目标</Button>
                </section>
              )
            })}
            <Button type="button" variant="outline" size="sm" className="w-fit"
              onClick={() => setD((prev) => ({ ...prev, stages: [...prev.stages, makeStage(platforms, accounts)] }))}><PlusIcon data-icon="inline-start" />添加阶段</Button>
          </div>
          {error ? <p role="alert" className="text-sm break-words text-destructive">{error}</p> : null}
        </div>
        <DialogFooter className="border-t p-4">
          <Button variant="outline" onClick={() => onOpenChange(false)} disabled={busy}>取消</Button>
          <Button onClick={() => void save()} disabled={busy}>{busy ? <Spinner data-icon="inline-start" /> : null}保存</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
