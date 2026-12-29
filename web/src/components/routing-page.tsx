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
import { Select, SelectContent, SelectGroup, SelectItem, SelectLabel, SelectTrigger, SelectValue } from "@/components/ui/select"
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

function makeTarget(type: RoutingTargetType): DraftTarget {
  return { type, target_id: "", weight: "1", savedWeight: 1 }
}

function makeStage(platforms: TypeItem[], type?: RoutingTargetType): DraftStage {
  const targetType = type ?? (platforms.length ? "platform" : "account")
  return { targets: [makeTarget(targetType)] }
}

const strategyLabels = {
  round_robin: "等权轮转",
  weighted_round_robin: "加权轮转",
  fill_first: "固定优先",
} as const

const rebindLabels = {
  any: "换号后改绑",
  quota: "账号不可用才改绑",
  never: "固定不换号",
} as const

const exhaustedLabels = {
  stop: "报错",
  fallback_all: "试规则外账号",
} as const

const effortOptions = [
  { value: "default", label: "客户端默认" },
  { value: "minimal", label: "最低（minimal）" },
  { value: "low", label: "低（low）" },
  { value: "medium", label: "中（medium）" },
  { value: "high", label: "高（high）" },
  { value: "xhigh", label: "很高（xhigh）" },
  { value: "max", label: "最高（max）" },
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

function patternKind(pattern: string) {
  if (pattern === "*") return "默认"
  if (/[*?[\\]/.test(pattern)) return "通配"
  return "精确"
}

function strategyLabel(strategy: RoutingStrategy) {
  return strategy ? strategyLabels[strategy] : "默认"
}

function rebindLabel(rebind: RebindOn) {
  return rebind ? rebindLabels[rebind] : "默认"
}

function exhaustedLabel(value: OnExhausted) {
  return value === "fallback_all" ? exhaustedLabels.fallback_all : exhaustedLabels.stop
}

function strategyHelp(strategy: RoutingStrategy) {
  switch (strategy) {
    case "round_robin": return "平均轮流。"
    case "weighted_round_robin": return "按权重轮流。"
    case "fill_first": return "先用第一个可用的。"
    default: return ""
  }
}

function rebindHelp(rebind: RebindOn) {
  switch (rebind) {
    case "any": return "换号成功后改绑新账号。"
    case "quota": return "限流、额度、鉴权、键不支持、停用才改绑。"
    case "never": return "一直用原账号。"
    default: return ""
  }
}

function exhaustedHelp(value: OnExhausted) {
  return value === "fallback_all" ? "再试规则没列出的账号。" : ""
}

function optionLabel(items: { value: string; label: string }[], value: unknown, fallback = "") {
  return items.find((item) => item.value === String(value ?? ""))?.label ?? fallback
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

  const openNew = () => setEditing(blankDraft(platforms))

  return (
    <>
      <PageHeader
        title="路由"
        description="模型从上到下匹配，命中后按里面的顺序选账号。"
        actions={<Button size="sm" onClick={openNew} disabled={types.loading || accounts.loading}><PlusIcon data-icon="inline-start" />新建规则</Button>}
      />
      {rules.error ? <LoadError message={rules.error} onRetry={rules.reload} /> : null}
      {types.error ? <LoadError message={types.error} onRetry={types.reload} /> : null}
      {accounts.error ? <LoadError message={accounts.error} onRetry={accounts.reload} /> : null}

      <Card>
        <CardHeader>
          <CardTitle>路由模拟</CardTitle>
          <CardDescription>看会命中哪条规则、先选谁、跳过谁；不发真实请求。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <form className="grid gap-3 md:grid-cols-[minmax(0,1fr)_minmax(10rem,0.6fr)_minmax(9rem,0.5fr)_auto] md:items-end" onSubmit={(e) => { e.preventDefault(); void simulate() }}>
            <Field>
              <FieldLabel htmlFor="routing-sim-model">模型名</FieldLabel>
              <Input id="routing-sim-model" className="font-mono" placeholder="例如 deepseek-flash、gpt-6.1-sol" value={model}
                onChange={(e) => { invalidateSim(); setModel(e.target.value) }} aria-label="模拟的模型名" />
            </Field>
            <Field>
              <FieldLabel>客户端</FieldLabel>
              <Select value={client} items={clients.map((item) => ({ value: item.name, label: item.title || item.name }))}
                onValueChange={(value) => { invalidateSim(); setClientChoice(String(value ?? "")) }}>
                <SelectTrigger className="w-full" aria-label="模拟客户端"><SelectValue placeholder="选择客户端">{(value) => clients.find((item) => item.name === value)?.title ?? clients.find((item) => item.name === value)?.name ?? "选择客户端"}</SelectValue></SelectTrigger>
                <SelectContent>
                  {clients.map((item) => <SelectItem key={item.name} value={item.name}>{item.title || item.name}</SelectItem>)}
                </SelectContent>
              </Select>
            </Field>
            <Field>
              <FieldLabel>推理强度</FieldLabel>
              <Select value={effort || "default"} items={effortOptions}
                onValueChange={(value) => { invalidateSim(); setEffort(value === "default" ? "" : String(value ?? "")) }}>
                <SelectTrigger className="w-full" aria-label="模拟思考档位"><SelectValue>{(value) => optionLabel(effortOptions, value, "客户端默认")}</SelectValue></SelectTrigger>
                <SelectContent>
                  {effortOptions.map((option) => <SelectItem key={option.value} value={option.value}>{option.label}</SelectItem>)}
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
          没有规则时，默认走全部账号。
        </EmptyState>
      ) : null}

      <div className="grid gap-4">
        {list.map((rule, index) => {
          const shadow = rule.enabled && rule.shadowed_by
            ? list.find((item) => item.id === rule.shadowed_by)
            : undefined
          const targetCounts = effectiveTargetCounts(rule.stages, accts)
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
                {[rule.strategy ? strategyLabel(rule.strategy) : "", rule.rebind_on ? rebindLabel(rule.rebind_on) : "", rule.on_exhausted === "fallback_all" ? exhaustedLabel(rule.on_exhausted) : ""].some(Boolean) ? (
                  <div className="text-xs text-muted-foreground">
                    {[rule.strategy ? strategyLabel(rule.strategy) : "", rule.rebind_on ? rebindLabel(rule.rebind_on) : "", rule.on_exhausted === "fallback_all" ? exhaustedLabel(rule.on_exhausted) : ""].filter(Boolean).join(" · ")}
                  </div>
                ) : null}
                <div className="flex flex-col gap-2">
                  {rule.stages.map((stage, stageIndex) => (
                    <React.Fragment key={stageIndex}>
                      {stageIndex > 0 ? (
                        <div className="flex items-center gap-1 pl-2 text-[11px] text-muted-foreground">
                          <ChevronDownIcon className="size-3" />都不可用再试下面
                        </div>
                      ) : null}
                      <div className="flex flex-col gap-2 rounded-lg border p-3 sm:flex-row sm:flex-wrap sm:items-center">
                        <Badge variant="secondary" className="w-fit shrink-0">第 {stageIndex + 1} 优先</Badge>
                        <div className="flex min-w-0 flex-1 flex-wrap gap-2">
                          {stage.targets.map((target, targetIndex) => (
                            <span key={`${target.type}-${target.target_id}-${targetIndex}`} className="flex max-w-full flex-wrap items-center gap-1.5 rounded-md border bg-background px-2 py-1 text-xs">
                              {target.type === "platform"
                                ? <><PlatformTag platform={target.target_id} /><span className="text-muted-foreground">{targetCounts[stageIndex]?.[targetIndex] ?? 0} 个账号</span></>
                                : <><span className="text-muted-foreground">账号</span><span className="break-all font-mono">{accountLabel(target.target_id)}</span></>}
                              {rule.strategy === "weighted_round_robin" ? <span className="text-muted-foreground">权重 {target.weight}</span> : null}
                            </span>
                          ))}
                        </div>
                      </div>
                    </React.Fragment>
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
        description="删除后，匹配它的模型会继续匹配后面的规则。"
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
          <dt className="text-xs text-muted-foreground">实际匹配的模型名</dt>
          <dd className="mt-1 break-all font-mono text-xs" data-slot="routing-route-key">{sim.route_key || "-"}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-xs text-muted-foreground">客户端</dt>
          <dd className="mt-1">{clientTitle || sim.client || "-"}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-xs text-muted-foreground">预计首选账号</dt>
          <dd className="mt-1 break-all font-mono text-xs" data-slot="routing-next">{sim.next || "无"}</dd>
        </div>
        <div className="min-w-0">
          <dt className="text-xs text-muted-foreground">命中规则</dt>
          <dd className="mt-1 flex flex-wrap items-center gap-2">
            {sim.rule_id
              ? <><code className="break-all rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{sim.rule_pattern}</code><Badge variant="outline">{patternKind(sim.rule_pattern)}</Badge></>
              : <span>未命中，按默认账号池分配</span>}
          </dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">选号方式</dt>
          <dd className="mt-1" data-slot="routing-effective-strategy">{strategyLabel(sim.strategy)}</dd>
        </div>
        <div>
          <dt className="text-xs text-muted-foreground">换号 / 都用不了</dt>
          <dd className="mt-1 text-xs">{rebindLabel(sim.rebind_on)}；{exhaustedLabel(sim.on_exhausted)}</dd>
        </div>
      </dl>
      {sim.warnings.length ? (
        <div className="flex flex-col gap-1 rounded-md bg-amber-500/10 px-3 py-2" data-slot="routing-sim-warnings">
          {sim.warnings.map((warning, index) => <p key={`${index}-${warning}`} className="text-xs text-amber-700 dark:text-amber-400">{warning}</p>)}
        </div>
      ) : null}
      <div className="flex flex-col gap-2">
        <div>
          <h3 className="text-sm font-medium">候选账号（按优先阶段列出）</h3>
          <p className="mt-0.5 text-xs text-muted-foreground">按优先阶段列出，不可用的账号会跳过。</p>
        </div>
        {sim.candidates.length ? sim.candidates.map((candidate, index) => {
          const target = candidate.target
          const stageLabel = target
            ? `第 ${candidate.stage + 1} 优先`
            : sim.rule_id ? "规则外兜底账号" : "默认账号"
          return (
            <div key={`${candidate.stage}-${candidate.account}-${index}`} data-candidate={candidate.account} data-stage={candidate.stage}
              className={cn("flex flex-col gap-2 rounded-md border bg-muted/30 px-3 py-2 text-xs", candidate.account === sim.next && "border-primary/40")}>
              <div className="flex flex-wrap items-center gap-2">
                <Badge variant="outline">{stageLabel}</Badge>
                <span className="break-all font-mono font-medium">{candidate.account}</span>
                <PlatformTag platform={candidate.platform} />
                {candidate.account === sim.next ? <Badge variant="secondary">首选</Badge> : null}
                <span className={cn("font-medium sm:ml-auto", candidate.available ? "text-emerald-600 dark:text-emerald-400" : "text-destructive")}>
                  {candidate.available ? "可用" : "不可用"}
                </span>
              </div>
              <div className="flex flex-wrap gap-x-4 gap-y-1 text-muted-foreground">
                {target
                  ? <>
                      <span>来自：{target.type === "platform"
                        ? `平台「${platformLabel(target.target_id)}」（全部账号）`
                        : `账号「${target.target_id}」`}</span>
                      {sim.strategy === "weighted_round_robin" ? <span>权重 {target.weight}</span> : null}
                    </>
                  : <span>{sim.rule_id ? "规则没列出的其他账号" : "未命中规则，默认分配"}</span>}
                {candidate.upstream_model ? <span className="break-all">发给上游的模型名：<code className="font-mono text-foreground">{candidate.upstream_model}</code></span> : null}
              </div>
              {!candidate.available && candidate.reason ? <p className="text-destructive">跳过原因：{candidate.reason}</p> : null}
            </div>
          )
        }) : <p className="text-xs text-muted-foreground">没有候选账号。</p>}
      </div>
    </div>
  )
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

function targetSummary(target: DraftTarget, platforms: TypeItem[], accounts: Account[], weighted: boolean, count: number) {
  const weight = weighted ? `，权重 ${target.weight || "?"}` : ""
  if (!target.target_id) return "未选择"
  if (target.type === "platform") {
    const platform = platforms.find((item) => item.name === target.target_id)
    return platform ? `平台 ${platform.title}（${count} 个账号${weight}）` : `平台 ${target.target_id}（不存在${weight}）`
  }
  const account = accounts.find((item) => item.id === target.target_id)
  return account ? `账号 ${account.id}（${platformLabel(account.platform)}${weight}）` : `账号 ${target.target_id}（不存在${weight}）`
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
  const [showAdvanced, setShowAdvanced] = React.useState(() =>
    initial.strategy !== "" || initial.rebind_on !== "" || initial.on_exhausted !== "stop")
  const weighted = d.strategy === "weighted_round_robin"

  const platformOptions = React.useMemo(() => platforms.map((platform) => ({
    value: `platform:${platform.name}`,
    kind: "platform" as const,
    id: platform.name,
    label: `平台 · ${platform.title}（全部账号）`,
  })), [platforms])
  const accountOptions = React.useMemo(() => accounts.map((account) => ({
    value: `account:${account.id}`,
    kind: "account" as const,
    id: account.id,
    label: `账号 · ${account.id}（${platformLabel(account.platform)}）`,
  })), [accounts])
  const targetOptions = React.useMemo(() => [...platformOptions, ...accountOptions], [platformOptions, accountOptions])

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
    if (!body.stages.length || body.stages.some((stage) => !stage.targets.length)) { setError("每个优先至少选一个平台或账号"); return }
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

  const strategyItems = [
    { value: "default", label: "默认" },
    { value: "round_robin", label: "等权轮转" },
    { value: "weighted_round_robin", label: "加权轮转" },
    { value: "fill_first", label: "固定优先" },
  ]
  const rebindItems = [
    { value: "default", label: "默认" },
    { value: "any", label: "换号成功就改绑" },
    { value: "quota", label: "账号不可用才改绑" },
    { value: "never", label: "固定不换号" },
  ]
  const exhaustedItems = [
    { value: "stop", label: "报错" },
    { value: "fallback_all", label: "试规则外账号" },
  ]
  const customOptions = [
    d.strategy ? strategyLabel(d.strategy) : "",
    d.rebind_on ? rebindLabel(d.rebind_on) : "",
    d.on_exhausted === "fallback_all" ? exhaustedLabel(d.on_exhausted) : "",
  ].filter(Boolean)
  const advancedSummary = customOptions.length ? customOptions.join(" · ") : "默认"
  const targetCounts = effectiveTargetCounts(d.stages, accounts)
  const preview = [
    `模型 ${d.pattern.trim() || "（未填）"}`,
    ...d.stages.map((stage, index) => `第 ${index + 1} 优先 ${stage.targets.map((target, targetIndex) => targetSummary(target, platforms, accounts, weighted, targetCounts[index]?.[targetIndex] ?? 0)).join("、") || "未选择"}`),
    d.on_exhausted === "fallback_all" ? "都不可用试规则外账号" : "都不可用报错",
  ].join(" → ")

  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(90svh,52rem)] flex-col gap-0 p-0 sm:max-w-3xl">
        <DialogHeader className="border-b p-4">
          <DialogTitle>{d.id ? "编辑路由规则" : "新建路由规则"}</DialogTitle>
          <DialogDescription>设置匹配模型和账号优先级。</DialogDescription>
        </DialogHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto p-4">
          <div className="rounded-lg border bg-muted/30 px-3 py-2 text-sm leading-relaxed" data-slot="rule-preview">
            <span className="text-xs text-muted-foreground">效果预览：</span>{preview}
          </div>
          <section className="flex flex-col gap-3">
            <h3 className="text-sm font-medium">模型</h3>
            <div className="grid gap-4 sm:grid-cols-[minmax(0,1fr)_minmax(12rem,0.7fr)]">
              <Field>
                <FieldLabel htmlFor="routing-pattern">模型匹配模式</FieldLabel>
                <Input id="routing-pattern" className="font-mono" placeholder="deepseek-* 或 *" value={d.pattern}
                  onChange={(e) => setD((prev) => ({ ...prev, pattern: e.target.value }))} />
                <FieldDescription>精确名、通配（如 <code>deepseek-*</code>），或 <code>*</code> 全部模型。</FieldDescription>
              </Field>
              <Field>
                <FieldLabel htmlFor="routing-note">备注（可选）</FieldLabel>
                <Input id="routing-note" placeholder="例如：DeepSeek 官方优先" value={d.note}
                  onChange={(e) => setD((prev) => ({ ...prev, note: e.target.value }))} />
              </Field>
            </div>
            <div className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              <span>快捷：</span>
              {[
                { label: "全部模型 *", value: "*" },
                { label: "deepseek-*", value: "deepseek-*" },
                { label: "claude-*", value: "claude-*" },
                { label: "gpt-*", value: "gpt-*" },
              ].map((item) => (
                <Button key={item.value} type="button" variant="outline" size="xs" onClick={() => setD((prev) => ({ ...prev, pattern: item.value }))}>{item.label}</Button>
              ))}
            </div>
            <label className="flex w-fit cursor-pointer items-center gap-2 text-sm">
              <Switch checked={d.enabled} onCheckedChange={(value) => setD((prev) => ({ ...prev, enabled: value }))} aria-label="启用这条规则" />
              启用这条规则
            </label>
          </section>

          <section className="flex flex-col gap-3">
            <h3 className="text-sm font-medium">优先顺序</h3>
            {d.stages.map((stage, stageIndex) => {
              const title = `第 ${stageIndex + 1} 优先`
              return (
                <React.Fragment key={stageIndex}>
                {stageIndex > 0 ? (
                  <div className="flex items-center gap-1 pl-2 text-[11px] text-muted-foreground">
                    <ChevronDownIcon className="size-3" />都不可用再试下面
                  </div>
                ) : null}
                <section className="flex flex-col gap-3 rounded-lg border p-3" data-stage-index={stageIndex}>
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    <div className="flex items-center gap-2">
                      <h4 className="text-sm font-medium">{title}</h4>
                      <Badge variant="outline">{stageIndex === 0 ? "先用" : "备用"}</Badge>
                    </div>
                    <div className="flex items-center gap-1">
                      <Button type="button" variant="ghost" size="icon-sm" disabled={stageIndex === 0} aria-label={`${title}上移`} onClick={() => moveStage(stageIndex, -1)}><ChevronUpIcon /></Button>
                      <Button type="button" variant="ghost" size="icon-sm" disabled={stageIndex === d.stages.length - 1} aria-label={`${title}下移`} onClick={() => moveStage(stageIndex, 1)}><ChevronDownIcon /></Button>
                      <Button type="button" variant="ghost" size="icon-sm" disabled={d.stages.length <= 1} aria-label={`删除${title}`}
                        onClick={() => setD((prev) => ({ ...prev, stages: prev.stages.filter((_, i) => i !== stageIndex) }))}><Trash2Icon /></Button>
                    </div>
                  </div>
                  <div className="flex flex-col gap-2">
                    {stage.targets.map((target, targetIndex) => {
                      const currentValue = `${target.type}:${target.target_id}`
                      const missing = target.target_id !== "" && !targetOptions.some((option) => option.value === currentValue)
                      const items = missing
                        ? [...targetOptions, { value: currentValue, kind: target.type, id: target.target_id, label: `${target.target_id}（不存在）` }]
                        : targetOptions
                      return (
                        <div key={targetIndex} data-target-index={targetIndex} className="flex flex-col gap-2 rounded-md bg-muted/30 p-2 sm:flex-row sm:items-center">
                          <Select value={target.target_id ? currentValue : null} items={items.map((option) => ({ value: option.value, label: option.label }))}
                            onValueChange={(value) => {
                              const found = targetOptions.find((option) => option.value === String(value ?? ""))
                              if (found) setTarget(stageIndex, targetIndex, { type: found.kind, target_id: found.id })
                            }}>
                            <SelectTrigger className="min-w-0 flex-1" aria-label={`${title}目标 ${targetIndex + 1}`}><SelectValue placeholder="选择平台或账号">{(value) => optionLabel(items, value, "选择平台或账号")}</SelectValue></SelectTrigger>
                            <SelectContent>
                              {platformOptions.length ? (
                                <SelectGroup>
                                  <SelectLabel>平台（该平台下的全部账号）</SelectLabel>
                                  {platformOptions.map((option) => <SelectItem key={option.value} value={option.value}>{option.label}</SelectItem>)}
                                </SelectGroup>
                              ) : null}
                              {accountOptions.length ? (
                                <SelectGroup>
                                  <SelectLabel>账号（只走这一个账号）</SelectLabel>
                                  {accountOptions.map((option) => <SelectItem key={option.value} value={option.value}>{option.label}</SelectItem>)}
                                </SelectGroup>
                              ) : null}
                              {missing ? (
                                <SelectGroup>
                                  <SelectLabel>当前保存的值</SelectLabel>
                                  <SelectItem value={currentValue}>{target.target_id}（不存在）</SelectItem>
                                </SelectGroup>
                              ) : null}
                            </SelectContent>
                          </Select>
                          {weighted ? (
                            <label className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground">
                              权重
                              <Input className="w-24" type="number" min={1} max={maxWeight} step={1} aria-label={`${title}目标 ${targetIndex + 1} 权重`}
                                value={target.weight} onChange={(e) => setTarget(stageIndex, targetIndex, { weight: e.target.value })} />
                            </label>
                          ) : null}
                          <Button type="button" variant="ghost" size="icon-sm" className="self-end sm:self-auto" aria-label={`删除${title}目标 ${targetIndex + 1}`}
                            disabled={stage.targets.length <= 1}
                            onClick={() => setStage(stageIndex, (current) => ({ ...current, targets: current.targets.filter((_, i) => i !== targetIndex) }))}><Trash2Icon /></Button>
                        </div>
                      )
                    })}
                  </div>
                  <Button type="button" variant="outline" size="sm" className="w-fit" onClick={() => setStage(stageIndex, (current) => ({
                    targets: [...current.targets, makeTarget(current.targets[0]?.type ?? (platforms.length ? "platform" : "account"))],
                  }))}><PlusIcon data-icon="inline-start" />添加平台或账号</Button>
                </section>
                </React.Fragment>
              )
            })}
            <Button type="button" variant="outline" size="sm" className="w-fit"
              onClick={() => setD((prev) => ({ ...prev, stages: [...prev.stages, makeStage(platforms)] }))}><PlusIcon data-icon="inline-start" />添加备用优先</Button>
          </section>

          <div className="rounded-lg border">
            <button type="button" className="flex w-full items-center justify-between gap-3 p-3 text-left hover:bg-muted/30"
              aria-expanded={showAdvanced} onClick={() => setShowAdvanced((value) => !value)}>
              <span className="flex min-w-0 items-center gap-2">
                <span className="text-sm font-medium">高级选项</span>
                <span className="truncate text-xs text-muted-foreground">{advancedSummary}</span>
              </span>
              <ChevronDownIcon className={cn("size-4 shrink-0 text-muted-foreground transition-transform", showAdvanced && "rotate-180")} />
            </button>
            {showAdvanced ? (
              <div className="grid gap-4 border-t p-3 sm:grid-cols-3">
                <Field>
                  <FieldLabel>选号方式</FieldLabel>
                  <Select value={d.strategy || "default"} items={strategyItems}
                    onValueChange={(value) => setD((prev) => ({ ...prev, strategy: (value === "default" ? "" : value) as RoutingStrategy }))}>
                    <SelectTrigger className="w-full" aria-label="路由策略"><SelectValue>{(value) => optionLabel(strategyItems, value, "默认")}</SelectValue></SelectTrigger>
                    <SelectContent>
                      {strategyItems.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                    </SelectContent>
                  </Select>
                  {strategyHelp(d.strategy) ? <FieldDescription>{strategyHelp(d.strategy)}</FieldDescription> : null}
                </Field>
                <Field>
                  <FieldLabel>会话换号</FieldLabel>
                  <Select value={d.rebind_on || "default"} items={rebindItems}
                    onValueChange={(value) => setD((prev) => ({ ...prev, rebind_on: (value === "default" ? "" : value) as RebindOn }))}>
                    <SelectTrigger className="w-full" aria-label="会话改绑条件"><SelectValue>{(value) => optionLabel(rebindItems, value, "默认")}</SelectValue></SelectTrigger>
                    <SelectContent>
                      {rebindItems.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                    </SelectContent>
                  </Select>
                  {rebindHelp(d.rebind_on) ? <FieldDescription>{rebindHelp(d.rebind_on)}</FieldDescription> : null}
                </Field>
                <Field>
                  <FieldLabel>都用不了时</FieldLabel>
                  <Select value={d.on_exhausted} items={exhaustedItems}
                    onValueChange={(value) => setD((prev) => ({ ...prev, on_exhausted: value as OnExhausted }))}>
                    <SelectTrigger className="w-full" aria-label="候选用完后的做法"><SelectValue>{(value) => optionLabel(exhaustedItems, value, "报错")}</SelectValue></SelectTrigger>
                    <SelectContent>
                      {exhaustedItems.map((item) => <SelectItem key={item.value} value={item.value}>{item.label}</SelectItem>)}
                    </SelectContent>
                  </Select>
                  {exhaustedHelp(d.on_exhausted) ? <FieldDescription>{exhaustedHelp(d.on_exhausted)}</FieldDescription> : null}
                </Field>
              </div>
            ) : null}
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
