import * as React from "react"
import { ChevronDownIcon, ChevronUpIcon, PlusIcon, RouteIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/confirm-dialog"
import { PageHeader } from "@/components/page-header"
import { EmptyState, LoadError } from "@/components/states"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { Switch } from "@/components/ui/switch"
import { api, type Account, type PlatformDoc, type RoutingRule, type RoutingRuleInput, type RoutingSimulation, type RoutingTargetType } from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { cn } from "@/lib/utils"

type DraftTarget = { type: RoutingTargetType; target_id: string; weight: string }
type DraftLayer = { targets: DraftTarget[] }
type Draft = { id?: number; pattern: string; enabled: boolean; fallback_rest: boolean; note: string; sort_order: number; layers: DraftLayer[] }

/** 一条规则按层拆成草稿。 */
function draftOf(r: RoutingRule): Draft {
  const tiers = [...new Set(r.targets.map((t) => t.tier))].sort((a, b) => a - b)
  const layers: DraftLayer[] = (tiers.length ? tiers : [0]).map((tier) => ({
    targets: r.targets.filter((t) => t.tier === tier).sort((a, b) => a.seq - b.seq)
      .map((t) => ({ type: t.type, target_id: t.target_id, weight: String(t.weight || 1) })),
  }))
  return { id: r.id, pattern: r.pattern, enabled: r.enabled, fallback_rest: r.fallback_rest, note: r.note, sort_order: r.sort_order, layers }
}

function blankDraft(sort: number, platforms: PlatformDoc[], accounts: Account[]): Draft {
  const type: RoutingTargetType = accounts.length ? "account" : platforms.length ? "platform" : "account"
  const target_id = type === "account" ? accounts[0]?.id ?? "" : platforms[0]?.name ?? ""
  return { pattern: "", enabled: true, fallback_rest: false, note: "", sort_order: sort, layers: [{ targets: [{ type, target_id, weight: "1" }] }] }
}

function patternKind(pattern: string) {
  if (pattern === "*") return "默认"
  if (/[*?[\\]/.test(pattern)) return "通配"
  return "精确"
}

/** 列表按实际匹配优先级展示：精确 > 字面多的通配 > *；同具体度再按 sort_order、id（和后端一致）。 */
function matchOrder(a: RoutingRule, b: RoutingRule) {
  const exact = (p: string) => !/[*?[\\]/.test(p)
  if (exact(a.pattern) !== exact(b.pattern)) return exact(a.pattern) ? -1 : 1
  const literal = (p: string) => [...p].filter((c) => !"*?[]\\".includes(c)).length
  const la = literal(a.pattern), lb = literal(b.pattern)
  if (la !== lb) return lb - la
  if (a.pattern.length !== b.pattern.length) return b.pattern.length - a.pattern.length
  if (a.sort_order !== b.sort_order) return a.sort_order - b.sort_order
  return a.id - b.id
}

/** 网关 → 路由：按模型规则决定先用哪些平台/账号；层内轮流，层间回退。 */
export function RoutingPage() {
  const guard = useGuard()
  const rules = useLoad(api.routingRules)
  const platforms = useLoad(api.platforms)
  const accounts = useLoad(api.accounts)
  const [editing, setEditing] = React.useState<Draft | null>(null)
  const [deleting, setDeleting] = React.useState<RoutingRule | null>(null)
  const [model, setModel] = React.useState("")
  const [sim, setSim] = React.useState<RoutingSimulation | null>(null)
  const [simError, setSimError] = React.useState("")
  const [simming, setSimming] = React.useState(false)

  const list = rules.data?.rules ?? []
  const shown = [...list].sort(matchOrder)
  const pfs = platforms.data?.platforms ?? []
  const accts = accounts.data?.accounts ?? []
  const platformTitle = (name: string) => pfs.find((p) => p.name === name)?.title ?? name
  const accountLabel = (id: string) => {
    const a = accts.find((x) => x.id === id)
    return a ? `${a.id} · ${platformTitle(a.platform)}` : `${id}（不存在）`
  }

  const toggleEnabled = async (r: RoutingRule, enabled: boolean) => {
    try {
      await guard(() => api.updateRoutingRule(r.id, bodyOf({ ...draftOf(r), enabled })))
      rules.reload()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
    }
  }

  const simulate = async () => {
    if (!model.trim() || simming) return
    setSimming(true)
    setSimError("")
    try {
      setSim(await guard(() => api.simulateRouting(model.trim())))
    } catch (err) {
      setSim(null)
      setSimError(err instanceof Error ? err.message : String(err))
    } finally {
      setSimming(false)
    }
  }

  return (
    <>
      <PageHeader
        title="路由"
        description="按精确模型名、更具体的通配、* 的先后匹配规则；同一层按权重轮流，前一层不可用自动用下一层。"
        actions={<Button size="sm" onClick={() => setEditing(blankDraft(list.length, pfs, accts))}><PlusIcon data-icon="inline-start" />新建规则</Button>}
      />
      {rules.error ? <LoadError message={rules.error} onRetry={rules.reload} /> : null}

      <Card>
        <CardHeader>
          <CardTitle>路由模拟</CardTitle>
          <CardDescription>输入客户端请求的模型名，看命中哪条规则和候选账号顺序。</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          <form className="flex flex-wrap items-center gap-2" onSubmit={(e) => { e.preventDefault(); void simulate() }}>
            <Input className="w-full max-w-sm font-mono" placeholder="deepseek-v4 或 gpt-6.1-sol" value={model}
              onChange={(e) => setModel(e.target.value)} aria-label="模拟的模型名" />
            <Button size="sm" type="submit" disabled={!model.trim() || simming}>
              {simming ? <Spinner data-icon="inline-start" /> : null}模拟
            </Button>
          </form>
          {simError ? <p className="text-sm text-destructive">{simError}</p> : null}
          {sim ? (
            <div className="flex flex-col gap-2 rounded-lg border p-3" data-slot="routing-sim-result">
              <div className="flex flex-wrap items-center gap-2 text-sm">
                <span className="text-muted-foreground">命中：</span>
                {sim.rule_pattern
                  ? <><code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{sim.rule_pattern}</code>
                    <Badge variant="outline">{patternKind(sim.rule_pattern)}</Badge>
                    {sim.fallback_rest ? <Badge variant="secondary">链外兜底</Badge> : null}</>
                  : <span>默认（全部账号同一层）</span>}
              </div>
              {sim.warnings.map((w) => <p key={w} className="text-xs text-amber-600 dark:text-amber-400">{w}</p>)}
              {sim.candidates.length ? (
                <div className="flex flex-col gap-1">
                  {sim.candidates.map((c) => (
                    <div key={c.account} className="flex flex-wrap items-center gap-2 rounded-md bg-muted/40 px-2 py-1.5 text-xs">
                      <Badge variant="outline">第 {c.tier + 1} 层</Badge>
                      <span className="font-mono font-medium">{c.account}</span>
                      <span className="text-muted-foreground">{platformTitle(c.platform)}</span>
                      <span className={cn("ml-auto", c.available ? "text-emerald-600 dark:text-emerald-400" : "text-destructive")}>
                        {c.available ? "可用" : c.reason || "不可用"}
                      </span>
                    </div>
                  ))}
                </div>
              ) : <p className="text-xs text-muted-foreground">没有候选账号。</p>}
            </div>
          ) : null}
        </CardContent>
      </Card>

      {!list.length && !rules.loading ? (
        <EmptyState title="还没有路由规则" icon={<RouteIcon />}
          action={<Button size="sm" onClick={() => setEditing(blankDraft(list.length, pfs, accts))}><PlusIcon data-icon="inline-start" />新建规则</Button>}>
          没有规则匹配的模型按全部账号同一层轮流（账号页的旧优先级只在还没有任何规则时过渡使用）。
        </EmptyState>
      ) : null}

      <div className="grid gap-4">
        {shown.map((r) => {
          const tiers = [...new Set(r.targets.map((t) => t.tier))].sort((a, b) => a - b)
          return (
            <Card key={r.id} data-rule={r.id} className={cn(!r.enabled && "opacity-70")}>
              <CardHeader>
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="flex min-w-0 flex-col gap-1.5">
                    <div className="flex flex-wrap items-center gap-2">
                      <CardTitle className="font-mono text-base">{r.pattern}</CardTitle>
                      <Badge variant="outline">{patternKind(r.pattern)}</Badge>
                      {r.fallback_rest ? <Badge variant="secondary">链外兜底</Badge> : null}
                      {!r.enabled ? <Badge variant="secondary">已停用</Badge> : null}
                    </div>
                    {r.note ? <CardDescription>{r.note}</CardDescription> : null}
                  </div>
                  <div className="flex shrink-0 items-center gap-1">
                    <Switch checked={r.enabled} onCheckedChange={(v) => void toggleEnabled(r, v)} aria-label={`启用规则 ${r.pattern}`} />
                    <Button variant="outline" size="sm" onClick={() => setEditing(draftOf(r))}>编辑</Button>
                    <Button variant="ghost" size="icon-sm" aria-label={`删除规则 ${r.pattern}`} onClick={() => setDeleting(r)}><Trash2Icon /></Button>
                  </div>
                </div>
              </CardHeader>
              <CardContent>
                <div className="flex flex-col gap-2">
                  {tiers.map((tier, ti) => {
                    const ts = r.targets.filter((t) => t.tier === tier).sort((a, b) => a.seq - b.seq)
                    return (
                      <div key={tier} className="flex flex-wrap items-center gap-2 text-sm">
                        <Badge variant="secondary">第 {ti + 1} 层</Badge>
                        {ts.map((t) => (
                          <span key={`${t.type}-${t.target_id}`} className="rounded-md border bg-background px-2 py-1 text-xs">
                            <span className="text-muted-foreground">{t.type === "platform" ? "平台" : "账号"} · </span>
                            {t.type === "platform" ? platformTitle(t.target_id) : accountLabel(t.target_id)}
                            {t.weight > 1 ? <span className="text-muted-foreground"> · 权重 {t.weight}</span> : null}
                          </span>
                        ))}
                      </div>
                    )
                  })}
                  {!r.targets.length ? <p className="text-xs text-destructive">没有目标，模型会没有可用账号。</p> : null}
                </div>
              </CardContent>
            </Card>
          )
        })}
      </div>

      {editing ? (
        <RuleDialog draft={editing} onOpenChange={(open) => { if (!open) setEditing(null) }}
          platforms={pfs} accounts={accts} onSaved={() => { rules.reload(); setEditing(null) }} guard={guard} />
      ) : null}

      <ConfirmDialog open={deleting !== null} onOpenChange={(o) => { if (!o) setDeleting(null) }}
        title={`删除路由规则 ${deleting?.pattern ?? ""}？`} confirmText="删除"
        description="删掉后匹配的模型会按后面的规则或全部账号默认顺序走。"
        onConfirm={async () => {
          await guard(() => api.deleteRoutingRule(deleting!.id))
          rules.reload()
          toast.success("已删除")
        }} />
    </>
  )
}

/** 草稿转接口正文：层序号按当前层的顺序重编 0 起。 */
function bodyOf(d: Draft): RoutingRuleInput {
  return {
    pattern: d.pattern.trim(), enabled: d.enabled, strategy: "round_robin", fallback_rest: d.fallback_rest,
    sort_order: d.sort_order, note: d.note.trim(),
    targets: d.layers.flatMap((layer, tier) => layer.targets.map((t) => ({
      tier, type: t.type, target_id: t.target_id, weight: Math.max(1, Number(t.weight) || 1),
    }))),
  }
}

function RuleDialog({ draft: initial, onOpenChange, platforms, accounts, onSaved, guard }: {
  draft: Draft
  onOpenChange: (open: boolean) => void
  platforms: PlatformDoc[]
  accounts: Account[]
  onSaved: () => void
  guard: ReturnType<typeof useGuard>
}) {
  const [d, setD] = React.useState<Draft>(initial)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const setLayer = (li: number, fn: (layer: DraftLayer) => DraftLayer) =>
    setD((prev) => ({ ...prev, layers: prev.layers.map((l, i) => i === li ? fn(l) : l) }))
  const setTarget = (li: number, ti: number, patch: Partial<DraftTarget>) =>
    setLayer(li, (l) => ({ ...l, targets: l.targets.map((t, i) => i === ti ? { ...t, ...patch } : t) }))
  const moveLayer = (li: number, delta: number) => setD((prev) => {
    const to = li + delta
    if (to < 0 || to >= prev.layers.length) return prev
    const layers = [...prev.layers]
    ;[layers[li], layers[to]] = [layers[to], layers[li]]
    return { ...prev, layers }
  })
  const save = async () => {
    if (busy) return
    setError("")
    const id = d.id
    const body = bodyOf(d)
    if (!body.pattern) { setError("请填写模型匹配模式"); return }
    if (body.targets.some((t) => !t.target_id)) { setError("每个目标都要选平台或账号"); return }
    if (body.targets.length === 0) { setError("至少要有一层，每层至少一个目标"); return }
    setBusy(true)
    try {
      await guard(() => id ? api.updateRoutingRule(id, body) : api.addRoutingRule(body))
      toast.success("已保存")
      onSaved()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  const layerTitle = (li: number) => `第 ${li + 1} 层`
  return (
    <Dialog open onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(90svh,48rem)] flex-col gap-0 p-0 sm:max-w-2xl">
        <DialogHeader className="border-b p-4">
          <DialogTitle>{d.id ? "编辑路由规则" : "新建路由规则"}</DialogTitle>
          <DialogDescription>模型匹配模式支持精确名或通配（例 deepseek-*）；不匹配这条规则的模型用后面的规则。</DialogDescription>
        </DialogHeader>
        <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto p-4">
          <Field>
            <FieldLabel htmlFor="routing-pattern">模型匹配模式</FieldLabel>
            <Input id="routing-pattern" className="font-mono" placeholder="deepseek-* 或 *" value={d.pattern}
              onChange={(e) => setD((prev) => ({ ...prev, pattern: e.target.value }))} />
          </Field>
          <Field>
            <FieldLabel htmlFor="routing-note">备注</FieldLabel>
            <Input id="routing-note" value={d.note} onChange={(e) => setD((prev) => ({ ...prev, note: e.target.value }))} />
          </Field>
          <div className="flex flex-wrap gap-5">
            <label className="flex cursor-pointer items-center gap-2 text-sm">
              <Checkbox checked={d.enabled} onCheckedChange={(v) => setD((prev) => ({ ...prev, enabled: v === true }))} />启用
            </label>
            <label className="flex cursor-pointer items-center gap-2 text-sm">
              <Checkbox checked={d.fallback_rest} onCheckedChange={(v) => setD((prev) => ({ ...prev, fallback_rest: v === true }))} />
              链外兜底（这条规则的号都不可用时，用剩下的账号）
            </label>
          </div>
          <div className="flex flex-col gap-3">
            {d.layers.map((layer, li) => (
              <div key={li} className="flex flex-col gap-2 rounded-lg border p-3">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-sm font-medium">{layerTitle(li)}</span>
                  <div className="flex items-center gap-1">
                    <Button type="button" variant="ghost" size="icon-sm" disabled={li === 0} aria-label={`${layerTitle(li)}上移`} onClick={() => moveLayer(li, -1)}><ChevronUpIcon /></Button>
                    <Button type="button" variant="ghost" size="icon-sm" disabled={li === d.layers.length - 1} aria-label={`${layerTitle(li)}下移`} onClick={() => moveLayer(li, 1)}><ChevronDownIcon /></Button>
                    <Button type="button" variant="ghost" size="icon-sm" disabled={d.layers.length <= 1} aria-label={`删除${layerTitle(li)}`}
                      onClick={() => setD((prev) => ({ ...prev, layers: prev.layers.filter((_, i) => i !== li) }))}><Trash2Icon /></Button>
                  </div>
                </div>
                <div className="flex flex-col gap-2">
                  {layer.targets.map((t, ti) => {
                    const options = t.type === "platform"
                      ? platforms.map((p) => ({ value: p.name, label: p.title }))
                      : accounts.map((a) => ({ value: a.id, label: `${a.id} · ${a.platform || "-"}` }))
                    return (
                      <div key={ti} className="flex flex-wrap items-center gap-2">
                        <Select value={t.type} onValueChange={(v) => {
                          const type = String(v) as RoutingTargetType
                          const first = type === "platform" ? platforms[0]?.name ?? "" : accounts[0]?.id ?? ""
                          setTarget(li, ti, { type, target_id: first })
                        }} items={[{ value: "platform", label: "平台" }, { value: "account", label: "账号" }]}>
                          <SelectTrigger className="w-24" aria-label="目标类型"><SelectValue /></SelectTrigger>
                          <SelectContent>
                            <SelectItem value="platform">平台</SelectItem>
                            <SelectItem value="account">账号</SelectItem>
                          </SelectContent>
                        </Select>
                        <Select value={t.target_id} onValueChange={(v) => setTarget(li, ti, { target_id: String(v ?? "") })} items={options}>
                          <SelectTrigger className="min-w-40 flex-1" aria-label="路由目标"><SelectValue placeholder="请选择" /></SelectTrigger>
                          <SelectContent>{options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectContent>
                        </Select>
                        <Input className="w-20" type="number" min={1} aria-label="权重" title="权重" value={t.weight}
                          onChange={(e) => setTarget(li, ti, { weight: e.target.value })} />
                        <Button type="button" variant="ghost" size="icon-sm" aria-label="删除目标"
                          disabled={layer.targets.length <= 1}
                          onClick={() => setLayer(li, (l) => ({ ...l, targets: l.targets.filter((_, i) => i !== ti) }))}><Trash2Icon /></Button>
                      </div>
                    )
                  })}
                </div>
                <Button type="button" variant="outline" size="sm" className="w-fit" onClick={() => setLayer(li, (l) => ({
                  ...l, targets: [...l.targets, {
                    type: l.targets[0]?.type ?? (accounts.length ? "account" : "platform"),
                    target_id: l.targets[0]?.type === "platform" ? platforms[0]?.name ?? "" : accounts[0]?.id ?? "",
                    weight: "1",
                  }],
                }))}><PlusIcon data-icon="inline-start" />添加目标</Button>
              </div>
            ))}
            <Button type="button" variant="outline" size="sm" className="w-fit"
              onClick={() => setD((prev) => ({ ...prev, layers: [...prev.layers, {
                targets: [{ type: accounts.length ? "account" : "platform", target_id: accounts.length ? accounts[0]?.id ?? "" : platforms[0]?.name ?? "", weight: "1" }],
              }] }))}><PlusIcon data-icon="inline-start" />添加一层</Button>
          </div>
          {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
        </div>
        <DialogFooter className="border-t p-4">
          <Button variant="outline" onClick={() => onOpenChange(false)} disabled={busy}>取消</Button>
          <Button onClick={() => void save()} disabled={busy}>{busy ? <Spinner data-icon="inline-start" /> : null}保存</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
