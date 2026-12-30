import * as React from "react"
import { PlusIcon, RefreshCwIcon, SearchIcon } from "lucide-react"
import { toast } from "sonner"

import { AccountCard, type CardActions } from "@/components/accounts/account-card"
import type { JSONSchema } from "@/components/options-form"
import { AccountList } from "@/components/accounts/account-list"
import { BatchBar } from "@/components/accounts/batch-bar"
import { AddDialog } from "@/components/accounts/add-dialog"
import { allPlans, fixView, overrideNames, planMatches, statusOf, statusText, listColumns, matches, sortAccounts, sortOptions, viewDefaults, viewKey, type View } from "@/components/accounts/model"
import { PlatformDetails } from "@/components/accounts/platform-details"
import { usePlatformDetails } from "@/components/accounts/platform"
import { PlatformSettingsLink, SettingsDialog, type SettingsTab } from "@/components/accounts/settings-dialog"
import { TestDialog } from "@/components/accounts/test-dialog"
import { PlanFilter } from "@/components/accounts/plan"
import { CardGrid, ColumnsMenu, LayoutToggle, Toolbar } from "@/components/collection"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { PageHeader } from "@/components/page-header"
import { Segmented } from "@/components/segmented"
import { EmptyState, LoadError } from "@/components/states"
import { VendorDot } from "@/components/platform-tag"
import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs"
import { api, type Account, type AccountBatch, type CardUseResult } from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { useStored } from "@/hooks/use-stored"
import { windowName } from "@/lib/format"
import { formatMoney } from "@/lib/billing"
import { useLocation } from "@/lib/router"
import { errorBrief } from "@/lib/errors"
import { allPlatforms, platformLabel, setAccounts, setTypes, useTypes } from "@/lib/vendor"

/** 页面上一处“确认删除”：一个号（卡片上的删除）或一批（批量删除）。 */
type Deleting = { ids: string[] } | null

/** 用卡的 6 种结果各一句（v3-credits）。 */
const cardResultText: Record<CardUseResult, string> = {
  reset: "已重置", already_used: "这张卡已用过", not_limited: "没撞额度，不用卡",
  cooldown: "冷却中", ineligible: "不符合条件", unavailable: "暂不可用",
}

/** 批量改代理时先问新值。 */
type Asking = { ids: string[]; value: string } | null

/**
 * 账号页（设计稿第二节）：卡片和列表两种布局，共用一排筛选（按平台的标签页（动态，只列有账号的平台）、搜索、状态、凭据类型、排序）、
 * 批量操作和设置弹窗。一个“加号”按钮（选平台、认证方式、基本信息、凭证、完成）。选中一个平台时旁边有“平台默认设置”
 * （到接入设置页的这个平台）。选择记在浏览器里（rosetta.accounts.view）。默认卡片。
 */
export function AccountsPage() {
  const guard = useGuard()
  const { data, error, loading, reload } = useLoad(api.accounts)
  const [view, setView, setViewState] = useStored<View>(viewKey, viewDefaults, fixView)
  const [q, setQ] = React.useState("")
  const [plan, setPlan] = React.useState(allPlans)
  // 接入设置页“N 个账号在用”跳过来时带 ?platform=：切到这个平台的标签页。
  const wanted = useLocation().query.get("platform")
  const [applied, setApplied] = React.useState<string | null>(null)
  if (wanted && wanted !== applied) {
    setApplied(wanted)
    setViewState((v) => ({ ...v, tab: wanted, status: "all", auth: "all", billing: "all" }))
  }
  const [selected, setSelected] = React.useState<Set<string>>(() => new Set())
  const [busy, setBusy] = React.useState(false)
  const [round, setRound] = React.useState(0)
  const [adding, setAdding] = React.useState<{ relogin?: { id: string; platform: string } } | null>(null)
  const [asking, setAsking] = React.useState<Asking>(null)
  const [settings, setSettings] = React.useState<{ id: string; tab: SettingsTab } | null>(null)
  const [deleting, setDeleting] = React.useState<Deleting>(null)
  const [carding, setCarding] = React.useState<Account | null>(null)
  const [testing, setTesting] = React.useState<string[] | null>(null)

  const accounts = data?.accounts ?? []
  React.useEffect(() => { if (data) setAccounts(data.accounts) }, [data])
  useTypes() // 平台的显示名、图标、先后来自接入目录（App 进管理页时读一次，同步模型后更新）
  const changed = reload
  // 标签栏按平台分（用户 11-27 定），只列有账号的平台，按登记的先后；记住的标签没有了就看全部。
  const known = allPlatforms().map((p) => p.name)
  const used = [...known.filter((n) => accounts.some((a) => a.platform === n)),
    ...[...new Set(accounts.map((a) => a.platform))].filter((n) => n && !known.includes(n))]
  const tab = view.tab === "all" || used.includes(view.tab) ? view.tab : "all"
  const inTab = accounts.filter((a) => tab === "all" || a.platform === tab)
  // 套餐筛选（v4-plans）：选的套餐在这个标签页里没有了就看全部
  const planOn = inTab.some((a) => a.plan === plan) ? plan : allPlans
  const shown = sortAccounts(inTab.filter((a) =>
    matches(a, q.trim())
    && planMatches(a, planOn)
    && (view.auth === "all" || a.auth === view.auth)
    && (view.billing === "all" || a.billing === view.billing)
    && (view.status === "all" || statusOf(a) === view.status)), view.sort)
  const counts = { active: 0, limited: 0, error: 0, paused: 0 }
  for (const a of accounts) counts[statusOf(a)]++
  const settingsAccount = settings ? accounts.find((a) => a.id === settings.id) ?? null : null

  // 卡片上“自定义 N 项”里平台选项的中文名：照选项的 Schema。只为有改了平台选项的号的平台读详情。
  const { entries, ensure } = usePlatformDetails()
  const optionPlatforms = React.useMemo(() => {
    const list = data?.accounts ?? []
    return [...new Set(list.filter((a) => a.overrides.some((o) => !(o in overrideNames))).map((a) => a.platform))]
  }, [data])
  React.useEffect(() => { for (const n of optionPlatforms) ensure(n) }, [optionPlatforms, ensure])
  const titles = React.useMemo(() => {
    const out: Record<string, string> = {}
    for (const { detail } of Object.values(entries)) {
      for (const c of detail?.converters ?? []) {
        for (const [k, v] of Object.entries((c.schema as JSONSchema).properties ?? {})) if (v.title) out[k] ??= v.title
      }
    }
    return out
  }, [entries])
  const act: CardActions = {
    titles,
    select: (id, on) => setSelected((s) => {
      const n = new Set(s)
      if (on) n.add(id)
      else n.delete(id)
      return n
    }),
    models: (a) => setSettings({ id: a.id, tab: "models" }),
    relogin: (a) => { setRound((n) => n + 1); setAdding({ relogin: { id: a.id, platform: a.platform } }) },
    sync: async (a) => {
      const t = toast.loading(`正在同步 ${a.id} 的模型`)
      try {
        const r = await guard(() => api.syncAccount(a.id))
        if (r.error) toast.error(`${a.id} 同步模型失败：${errorBrief(r.error)}`, { id: t })
        else toast.success(`${a.id}：已同步 ${r.models.length} 个模型`, { id: t })
        reload()
      } catch (err) {
        toast.error(err instanceof Error ? err.message : String(err), { id: t })
      }
    },
    settings: (a) => setSettings({ id: a.id, tab: "basic" }),
    test: (a) => setTesting([a.id]),
    remove: (a) => setDeleting({ ids: [a.id] }),
    toggle: async (a, on) => {
      try {
        await guard(() => api.updateAccount(a.id, { enabled: on }))
        toast.success(on ? (a.cooldown ? `已清除 ${a.id} 的冷却` : `已启用 ${a.id}`) : `已暂停 ${a.id}`)
        reload()
      } catch (err) {
        toast.error(err instanceof Error ? err.message : String(err))
      }
    },
    refresh: async (a) => {
      const t = toast.loading(`正在刷新 ${a.id} 的令牌`)
      try {
        const r = await guard(() => api.refreshAccount(a.id))
        if (r.ok) toast.success(`${a.id} 令牌已刷新`, { id: t })
        else toast.error(`${a.id} 刷新令牌失败：${errorBrief(r.error ?? "") || "原因未知"}`, { id: t })
        reload()
      } catch (err) {
        toast.error(err instanceof Error ? err.message : String(err), { id: t })
      }
    },
    useCard: (a) => setCarding(a),
    probe: async (a) => {
      const t = toast.loading(`正在查询 ${a.id} 的额度`)
      try {
        const r = await guard(() => api.probeAccount(a.id))
        const usage = r.balance !== undefined ? `余额 ${formatMoney(r.balance, r.currency ?? "")}`
          : r.usage.map((u) => `${u.scope ? `${u.scope} ` : ""}${windowName(u.minutes, u.window_kind)} ${Math.round(u.used_percent)}%`).join("，")
        if (r.error) toast.error(`${a.id} 查询额度失败：${errorBrief(r.error, r.status)}`, { id: t })
        else toast.success(`${a.id}：${usage || "暂无额度数据"}`, { id: t })
        if (!r.error && r.cards_error) toast.warning(`${a.id} 查询重置卡失败：${errorBrief(r.cards_error)}`)
        reload()
      } catch (err) {
        toast.error(err instanceof Error ? err.message : String(err), { id: t })
      }
    },
  }

  const batch = async (b: AccountBatch) => {
    const { ids, action } = b
    setBusy(true)
    try {
      const r = await guard(() => api.batchAccounts(b))
      const bad = r.results.filter((x) => !x.ok)
      const verb = { enable: "启用", disable: "暂停", delete: "删除", proxy: "修改代理", refresh: "刷新令牌" }[action]
      if (bad.length) toast.warning(`已${verb} ${ids.length - bad.length} 个账号；${bad.map((x) => `${x.id}：${x.error}`).join("；")}`)
      else toast.success(`已${verb} ${ids.length} 个账号`)
      if (action === "delete") setSelected(new Set())
      reload()
    } catch (err) {
      toast.error(err instanceof Error ? err.message : String(err))
      throw err
    } finally {
      setBusy(false)
    }
  }

  /** 批量改代理：先问新值，再一个一个改（和改一个号同一套检查）。 */
  const askDone = async () => {
    if (!asking) return
    await batch({ ids: asking.ids, action: "proxy", proxy: asking.value.trim() }).catch(() => undefined)
    setAsking(null)
  }

  /** 同步全部平台的模型清单（POST /sync）；它回的接入目录里有各平台的模型数、新模型，一并更新。 */
  const syncAll = async () => {
    setBusy(true)
    try {
      const { types } = await guard(() => api.sync())
      setTypes(types)
      toast.success("模型已同步")
      reload()
    } catch (err) {
      toast.error(`同步模型失败：${err instanceof Error ? err.message : String(err)}`)
    } finally {
      setBusy(false)
    }
  }

  const tabs = [{ value: "all", label: "全部", count: accounts.length, platform: undefined as string | undefined },
    ...used.map((n) => ({ value: n, label: platformLabel(n), count: accounts.filter((a) => a.platform === n).length, platform: n }))]
  return (
    <PlatformDetails>
      <PageHeader
        title="账号"
        description={data ? `${accounts.length} 个账号 · ${counts.active} 个正常 · ${counts.limited + counts.error} 个异常 · ${counts.paused} 个暂停` : null}
        actions={
          <>
            <Button variant="outline" size="sm" disabled={busy || !data} onClick={() => void syncAll()}>
              <RefreshCwIcon data-icon="inline-start" />同步模型
            </Button>
            <Button size="sm" onClick={() => { setRound((n) => n + 1); setAdding({}) }}><PlusIcon data-icon="inline-start" />添加账号</Button>
          </>
        }
      />
      {error ? <LoadError message={error} onRetry={reload} /> : null}

      <div className="flex flex-col gap-4">
        <div className="flex flex-wrap items-center gap-3">
          <Tabs value={tab} onValueChange={(v) => setView({ tab: String(v) })}>
            <TabsList variant="line" className="h-auto! flex-wrap justify-start gap-y-2">
              {tabs.map((t) => (
                <TabsTrigger key={t.value} value={t.value} className="h-8 flex-none px-3">
                  {t.platform ? <VendorDot platform={t.platform} /> : null}
                  {t.label}
                  <span className="text-muted-foreground tabular-nums">{t.count}</span>
                </TabsTrigger>
              ))}
            </TabsList>
          </Tabs>
          {tab !== "all" ? <PlatformSettingsLink platform={tab} /> : null}
        </div>

        <Toolbar end={<>
          {view.layout === "list" ? <ColumnsMenu columns={listColumns} hidden={view.hidden} onChange={(hidden) => setView({ hidden })} /> : null}
          <LayoutToggle value={view.layout} onChange={(layout) => setView({ layout })} />
        </>}>
          <InputGroup className="w-full sm:w-72">
            <InputGroupAddon><SearchIcon /></InputGroupAddon>
            <InputGroupInput aria-label="搜索账号" placeholder="搜索" value={q} onChange={(e) => setQ(e.target.value)} />
          </InputGroup>
          <Segmented label="状态" value={view.status} onChange={(status) => setView({ status })}
            options={[{ value: "all", label: "全部" }, ...(["active", "limited", "error", "paused"] as const).map((s) => ({ value: s, label: statusText[s], count: counts[s] }))]} />
          <Segmented label="类型" value={view.auth} onChange={(auth) => setView({ auth })}
            options={[{ value: "all", label: "全部" }, { value: "oauth", label: "OAuth" }, { value: "apikey", label: "API Key" }]} />
          <Segmented label="计费" value={view.billing} onChange={(billing) => setView({ billing })}
            options={[{ value: "all", label: "全部" }, { value: "subscription", label: "订阅套餐" }, { value: "metered", label: "按量计费" }]} />
          <PlanFilter accounts={inTab} value={planOn} onChange={setPlan} />
          <Select value={view.sort} onValueChange={(v) => setView({ sort: v as View["sort"] })} items={sortOptions}>
            <SelectTrigger className="w-36" aria-label="排序"><SelectValue /></SelectTrigger>
            <SelectContent>{sortOptions.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectContent>
          </Select>
        </Toolbar>

        {loading && !data ? <CardGrid loading /> : data && accounts.length === 0 ? (
          <EmptyState title="暂无账号" action={<Button size="sm" onClick={() => { setRound((n) => n + 1); setAdding({}) }}><PlusIcon data-icon="inline-start" />添加账号</Button>} />
        ) : view.layout === "cards" ? (
          shown.length === 0 ? <EmptyState title="没有匹配的账号" /> : (
            <CardGrid>
              {shown.map((a) => <AccountCard key={a.id} account={a} selected={selected.has(a.id)} act={act} />)}
            </CardGrid>
          )
        ) : (
          <AccountList accounts={shown} hidden={view.hidden} pageSize={view.pageSize} onPageSize={(pageSize) => setView({ pageSize })} selected={selected} act={act} />
        )}
      </div>

      <BatchBar count={selected.size} total={shown.length} busy={busy}
        onAll={() => setSelected(new Set(shown.map((a) => a.id)))} onClear={() => setSelected(new Set())}
        onTest={() => setTesting([...selected])}
        onAction={(a) => {
          const ids = [...selected]
          if (a === "delete") setDeleting({ ids })
          else if (a === "proxy") setAsking({ ids, value: "" })
          else void batch({ ids, action: a }).catch(() => undefined)
        }} />

      <TestDialog key={testing?.join(",") ?? ""} ids={testing} onOpenChange={(o) => { if (!o) setTesting(null) }} onDone={reload} />
      <SettingsDialog account={settingsAccount} tab={settings?.tab ?? "basic"} onTab={(tab) => setSettings((s) => s && { ...s, tab })}
        onOpenChange={(o) => { if (!o) setSettings(null) }}
        onSaved={(newID) => {
          if (newID && settings) {
            const old = settings.id
            setSettings(null)
            setSelected((prev) => {
              if (!prev.has(old)) return prev
              const next = new Set(prev)
              next.delete(old)
              next.add(newID)
              return next
            })
          }
          reload()
        }}
        onRelogin={(a) => { setSettings(null); setRound((n) => n + 1); setAdding({ relogin: { id: a.id, platform: a.platform } }) }} />
      <AddDialog key={`a${round}`} open={adding !== null} onOpenChange={(o) => { if (!o) setAdding(null) }} relogin={adding?.relogin}
        onChanged={changed} onView={(id) => { setQ(id); setView({ tab: "all", status: "all", auth: "all", billing: "all" }) }} />
      <Dialog open={asking !== null} onOpenChange={(o) => { if (!o) setAsking(null) }}>
        <DialogContent className="sm:max-w-sm">
          <form className="grid gap-4" onSubmit={(e) => { e.preventDefault(); void askDone() }}>
            <DialogHeader><DialogTitle>修改 {asking?.ids.length ?? 0} 个账号的代理</DialogTitle></DialogHeader>
            <Field>
              <FieldLabel htmlFor="ask-v">代理</FieldLabel>
              <Input id="ask-v" autoComplete="off" spellCheck={false}
                placeholder="socks5://127.0.0.1:1080"
                value={asking?.value ?? ""} onChange={(e) => setAsking((x) => x && { ...x, value: e.target.value })} />
            </Field>
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => setAsking(null)}>取消</Button>
              <Button type="submit" disabled={busy}>保存</Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={carding !== null}
        onOpenChange={(o) => { if (!o) setCarding(null) }}
        title={`${carding?.id ?? ""} 使用重置卡？`}
        description="会用掉 1 张重置卡"
        confirmText="使用"
        onConfirm={async () => {
          if (!carding) return
          const id = carding.id
          const r = await guard(() => api.useCard(id))
          if (r.result === "reset") toast.success(`${id}：${cardResultText.reset}`)
          else if (r.result) toast.warning(`${id}：${cardResultText[r.result]}`)
          else if (r.unknown) toast.warning(`${id}：结果未确认，请稍后查询额度`)
          else toast.error(`${id} 使用重置卡失败：${errorBrief(r.error ?? "") || "原因未知"}`)
          reload()
        }}
      />
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => { if (!o) setDeleting(null) }}
        title={deleting && deleting.ids.length > 1 ? `删除 ${deleting.ids.length} 个账号？` : `删除 ${deleting?.ids[0] ?? ""}？`}
        description={<><span className="font-mono">{deleting?.ids.join("、")}</span>。删除后无法恢复</>}
        confirmText="删除"
        onConfirm={async () => {
          if (!deleting) return
          if (deleting.ids.length === 1) {
            await guard(() => api.deleteAccount(deleting.ids[0]))
            toast.success(`已删除 ${deleting.ids[0]}`)
            setSelected((s) => { const n = new Set(s); n.delete(deleting.ids[0]); return n })
            reload()
          } else await batch({ ids: deleting.ids, action: "delete" })
        }}
      />
    </PlatformDetails>
  )
}
