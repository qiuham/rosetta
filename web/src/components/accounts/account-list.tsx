import * as React from "react"
import { ChevronLeftIcon, ChevronRightIcon, SettingsIcon } from "lucide-react"

import { AccountMenu, type CardActions } from "@/components/accounts/account-card"
import { BalanceCell } from "@/components/accounts/balance"
import { cardsView, overrideNames, placeholderWindows, inferenceKind, shownUsage, subscriptionText } from "@/components/accounts/model"
import { PlanTag } from "@/components/accounts/plan"
import { useToday } from "@/components/accounts/today-tokens"
import { AccountState } from "@/components/account-state"
import { DataTable } from "@/components/data-table"
import { AuthTag, BillingTag, PlatformTag, PresetTag } from "@/components/platform-tag"
import { UsageMini } from "@/components/usage-bar"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Switch } from "@/components/ui/switch"
import type { Account } from "@/api/client"
import { formatCount, formatLeft, formatRate, formatShort, formatTime } from "@/lib/format"
import { columnHelper, type Columns } from "@/lib/table"
import { cn } from "@/lib/utils"

const col = columnHelper<Account>()

/** 数值列：右对齐、不换行。 */
const num = "text-right whitespace-nowrap"

/** 用量列：5h、7d 上下两小行（UsageMini，11-29 照 sub2api 改紧凑）。没有这两个窗口的 API key 号写 —。 */
function usageColumn(muted: (s: React.ReactNode) => React.ReactNode) {
  return col.display({
    id: "usage", header: "用量",
    cell: ({ row }) => {
      const a = row.original
      const ws = shownUsage(a)
      if (a.usage_capability === "quota" && ws.length) {
        return <div className="flex w-max flex-col gap-0.5">{ws.map((u) => <UsageMini key={`${u.scope}-${u.window_minutes}`} minutes={u.window_minutes} kind={u.window_kind} usage={u} />)}</div>
      }
      if (a.usage_capability === "quota") {
        return <div className="flex w-max flex-col gap-0.5">{placeholderWindows(a).map((w) => <UsageMini key={w.kind} minutes={w.minutes} kind={w.kind} usage={undefined} />)}</div>
      }
      return muted("—")
    },
  })
}

/** 今天的统计（和卡片同一份数，useToday）：tokens 今日 Token（短写法 55K）、hit 缓存命中、last 最近一次请求的时刻（今天没有写 —）。 */
function TodayCell({ id, what }: { id: string; what: "tokens" | "hit" | "last" }) {
  const t = useToday(id)
  const cls = "text-xs tabular-nums"
  if (what === "tokens") {
    const k = t?.tokens
    return <span className={cls} title={k ? `输入 ${k.input}，缓存读取 ${k.cache_read}，缓存创建 ${k.cache_write}，输出 ${k.output}` : undefined}>{formatCount(k?.total ?? 0)}</span>
  }
  if (what === "hit") return <span className={cls}>{t && t.tokens.total > 0 ? formatRate(t.tokens.hit_rate, 1) : "—"}</span>
  return <span className={cn(cls, "text-muted-foreground")} title={t?.last ? `${formatTime(t.last)}` : "今天还没用过"}>{t?.last ? formatShort(t.last) : "—"}</span>
}

function columns(act: CardActions, isSelected: (id: string) => boolean, all: { checked: boolean; some: boolean; toggle: (on: boolean) => void }): Columns<Account> {
  const muted = (s: React.ReactNode) => <span className="text-xs text-muted-foreground tabular-nums">{s}</span>
  return [
    col.display({
      id: "select",
      header: () => <Checkbox checked={all.checked} indeterminate={all.some && !all.checked} onCheckedChange={(v) => all.toggle(v === true)} aria-label="全选当前页" />,
      meta: { className: "w-8" },
      cell: ({ row }) => <Checkbox checked={isSelected(row.original.id)} onCheckedChange={(v) => act.select(row.original.id, v === true)} aria-label={`选择 ${row.original.id}`} />,
    }),
    col.accessor("id", {
      header: "名称",
      cell: ({ row }) => (
        <div className="flex min-w-0 flex-col">
          <span className="font-medium">{row.original.id}</span>
          <span className="max-w-48 truncate font-mono text-[11px] text-muted-foreground">{row.original.email || row.original.key_hint || "—"}</span>
        </div>
      ),
    }),
    col.display({ id: "platform", header: "平台", cell: ({ row }) => <PlatformTag platform={row.original.platform} /> }),
    col.display({ id: "preset", header: "产品预设", cell: ({ row }) => row.original.preset ? <PresetTag platform={row.original.platform} preset={row.original.preset} /> : muted("—") }),
    col.display({ id: "auth", header: "认证方式", cell: ({ row }) => <AuthTag auth={row.original.auth} /> }),
    col.display({ id: "billing", header: "计费方式", cell: ({ row }) => <BillingTag billing={row.original.billing} /> }),
    col.display({ id: "plan", header: "套餐名", cell: ({ row }) => row.original.plan ? <PlanTag account={row.original} /> : muted("—") }),
    col.display({ id: "state", header: "状态", cell: ({ row }) => <AccountState account={row.original} /> }),
    col.display({ id: "enabled", header: "调度", cell: ({ row }) => <Switch checked={row.original.enabled} onCheckedChange={(v) => act.toggle(row.original, v)} aria-label={`调度 ${row.original.id}`} /> }),
    usageColumn(muted),
    col.display({ id: "today", header: "今日 Token", meta: { className: num }, cell: ({ row }) => <TodayCell id={row.original.id} what="tokens" /> }),
    col.display({ id: "hit", header: "缓存命中", meta: { className: num }, cell: ({ row }) => <TodayCell id={row.original.id} what="hit" /> }),
    col.display({
      id: "cards", header: "重置卡", meta: { className: num },
      cell: ({ row }) => {
        const v = cardsView(row.original)
        return v ? <span className="text-xs font-medium tabular-nums" title={v.title} data-slot="cards">{v.text}</span> : muted("—")
      },
    }),
    col.display({ id: "balance", header: "余额", meta: { className: num }, cell: ({ row }) => <BalanceCell account={row.original} /> }),
    col.display({ id: "concurrency", header: "并发数", meta: { className: num }, cell: ({ row }) => muted(row.original.max_concurrency || "不限制") }),
    col.display({ id: "proxy", header: "代理", cell: ({ row }) => muted(row.original.proxy ? "代理" : "无代理") }),
    col.display({
      id: "custom", header: "自定义设置", meta: { className: num },
      cell: ({ row }) => {
        const names = row.original.overrides.map((o) => overrideNames[o] ?? act.titles[o] ?? o)
        return names.length ? <span className="text-xs tabular-nums" title={names.join("、")}>{names.length} 项</span> : muted("—")
      },
    }),
    col.display({ id: "models", header: "模型数", meta: { className: num }, cell: ({ row }) => muted(row.original.models_fetched_at ? row.original.models : "—") }),
    col.display({
      id: "subscription", header: "订阅到期", meta: { className: "text-right whitespace-nowrap" },
      cell: ({ row }) => {
        const until = row.original.subscription_until
        if (!until) return muted("—")
        const s = subscriptionText(until)
        return <span className={cn("text-xs tabular-nums", s.tone || "text-muted-foreground")} title={`${formatShort(until)} 到期`}>{s.short}</span>
      },
    }),
    col.display({
      id: "expires", header: "令牌过期", meta: { className: num },
      cell: ({ row }) => {
        const at = row.original.expires_at
        if (inferenceKind(row.original) === "apikey" || !at) return muted("—")
        return <span className="text-xs text-muted-foreground tabular-nums" title={`${formatShort(at)} 过期`}>{formatLeft(at) ?? "已过期"}</span>
      },
    }),
    col.display({ id: "last", header: "最近使用", meta: { className: num }, cell: ({ row }) => <TodayCell id={row.original.id} what="last" /> }),
    col.display({ id: "created", header: "创建时间", meta: { className: num }, cell: ({ row }) => muted(formatTime(row.original.created_at)) }),
    col.display({
      id: "actions",
      header: () => <span className="sr-only">操作</span>,
      meta: { className: "w-44 text-right" },
      cell: ({ row }) => (
        <div className="flex justify-end gap-1.5">
          <Button variant="outline" size="sm" aria-label={`编辑 ${row.original.id}`} onClick={() => act.settings(row.original)}><SettingsIcon data-icon="inline-start" />编辑</Button>
          <AccountMenu account={row.original} act={act} />
        </div>
      ),
    }),
  ]
}

/**
 * 列表布局（照 sub2api 的账号列表）：列能藏（“显示选项”，记在浏览器里），每页 20、50、100 个。
 * 排序、筛选在页面里做（账号接口一次回全部号），和卡片布局共用。
 */
export function AccountList({ accounts, hidden, pageSize, onPageSize, selected, act }: {
  accounts: Account[]
  hidden: string[]
  pageSize: number
  onPageSize: (n: number) => void
  selected: Set<string>
  act: CardActions
}) {
  const [page, setPage] = React.useState(0)
  const pages = Math.max(1, Math.ceil(accounts.length / pageSize))
  const current = Math.min(page, pages - 1)
  const rows = accounts.slice(current * pageSize, (current + 1) * pageSize)
  const allOn = rows.length > 0 && rows.every((a) => selected.has(a.id))
  const someOn = rows.some((a) => selected.has(a.id))
  const cols = columns(act, (id) => selected.has(id), { checked: allOn, some: someOn, toggle: (on) => rows.forEach((a) => act.select(a.id, on)) })
    .filter((c) => !hidden.includes(c.id ?? ""))
  return (
    <div className="flex flex-col gap-3">
      <DataTable columns={cols} data={rows} rowId={(a) => a.id} empty="没有匹配的账号" rowProps={(a) => ({ "data-state": selected.has(a.id) ? "selected" : undefined })} />
      <div className="flex flex-wrap items-center justify-end gap-3 text-xs text-muted-foreground">
        <span>共 {accounts.length} 个</span>
        <Select value={String(pageSize)} onValueChange={(v) => { onPageSize(Number(v)); setPage(0) }} items={[20, 50, 100].map((n) => ({ label: `每页 ${n} 条`, value: String(n) }))}>
          <SelectTrigger size="sm" className="w-28" aria-label="每页条数"><SelectValue /></SelectTrigger>
          <SelectContent>{[20, 50, 100].map((n) => <SelectItem key={n} value={String(n)}>每页 {n} 条</SelectItem>)}</SelectContent>
        </Select>
        <span className="tabular-nums">第 {current + 1} / {pages} 页</span>
        <Button variant="outline" size="icon-sm" aria-label="上一页" disabled={current === 0} onClick={() => setPage(current - 1)}><ChevronLeftIcon /></Button>
        <Button variant="outline" size="icon-sm" aria-label="下一页" disabled={current >= pages - 1} onClick={() => setPage(current + 1)}><ChevronRightIcon /></Button>
      </div>
    </div>
  )
}
