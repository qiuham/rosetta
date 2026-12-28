import * as React from "react"
import { RefreshCwIcon, SearchIcon, XIcon } from "lucide-react"

import { ColumnsMenu, Toolbar } from "@/components/collection"
import { StatCard } from "@/components/dashboard/stat-card"
import { DataTable } from "@/components/data-table"
import { PageHeader } from "@/components/page-header"
import { columns, requestColumns } from "@/components/requests/columns"
import { RequestDetailDialog } from "@/components/requests/detail-dialog"
import { LoadError } from "@/components/states"
import { Button } from "@/components/ui/button"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import { api, AuthError, type Performance, type RequestFilter, type RequestPage, type RequestRow, type Tokens } from "@/api/client"
import { beijingMidnight, beijingStamp, formatCount, formatDuration, formatRate, formatShort, formatTPS, outcomeText, transportText } from "@/lib/format"
import { useStored } from "@/hooks/use-stored"
import { href, navigate, useLocation } from "@/lib/router"
import { useSession } from "@/lib/session"

/** 时间范围的几个选项。from 在每次查询时算，所以“近 1 小时”总是相对现在。custom 是地址里带了 from、to（例如从账号卡片点进来）。 */
const ranges = [
  { value: "1h", label: "近 1 小时", from: () => beijingStamp(Date.now() - 3_600_000) },
  { value: "today", label: "今天", from: () => beijingMidnight() },
  { value: "24h", label: "近 24 小时", from: () => beijingStamp(Date.now() - 86_400_000) },
  { value: "7d", label: "近 7 天", from: () => beijingStamp(Date.now() - 7 * 86_400_000) },
  { value: "all", label: "全部", from: () => undefined },
] as const

type RangeKey = (typeof ranges)[number]["value"]

/** 地址里的筛选条件（/requests?account=cx02&from=…&to=…）。地址是唯一的来源：刷新、分享链接、从别的页点进来都一样。 */
const textKeys = ["user", "key", "account", "model", "status"] as const
const selectKeys = ["platform", "outcome", "transport"] as const
type Filters = Record<(typeof textKeys)[number] | (typeof selectKeys)[number], string> & {
  range: RangeKey
  from: string
  to: string
}

function readFilters(q: URLSearchParams): Filters {
  const get = (k: string) => q.get(k) ?? ""
  const range = (ranges.some((r) => r.value === q.get("range")) ? q.get("range") : "24h") as RangeKey
  return {
    range, from: get("from"), to: get("to"),
    user: get("user"), key: get("key"), account: get("account"), model: get("model"), status: get("status"),
    platform: get("platform"), outcome: get("outcome"), transport: get("transport"),
  }
}

/** 写回地址：默认值不写，地址短。 */
function writeFilters(f: Filters) {
  return href("/requests", {
    ...f,
    range: f.from || f.to || f.range === "24h" ? undefined : f.range,
  })
}

/** 发给接口的条件。 */
function toApi(f: Filters, admin: boolean): RequestFilter {
  const custom = f.from || f.to
  return {
    from: custom ? f.from || undefined : ranges.find((r) => r.value === f.range)?.from(),
    to: custom ? f.to || undefined : undefined,
    key: f.key, model: f.model, status: f.status,
    ...(admin ? { user: f.user, account: f.account, platform: f.platform } : {}),
    outcome: f.outcome as RequestFilter["outcome"],
    transport: f.transport as RequestFilter["transport"],
  }
}

/** 一个文字筛选框：按回车或离开输入框才写进地址、查接口（不在每改一个字时请求）。地址从外面变了（例如点了“清空”）就跟着变。 */
function FilterInput({ label, value, onCommit, className }: { label: string; value: string; onCommit: (v: string) => void; className?: string }) {
  const [text, setText] = React.useState(value)
  const [seen, setSeen] = React.useState(value)
  if (value !== seen) {
    setSeen(value)
    setText(value)
  }
  const commitText = () => {
    const next = text.trim()
    if (next !== value) onCommit(next)
  }
  return (
    <InputGroup className={className ?? "w-[calc(50%-0.25rem)] sm:w-36"}>
      <InputGroupAddon><SearchIcon /></InputGroupAddon>
      <InputGroupInput aria-label={label} placeholder={label} value={text} onChange={(e) => setText(e.target.value)}
        onBlur={commitText} onKeyDown={(e) => { if (e.key === "Enter" && !e.nativeEvent.isComposing) e.currentTarget.blur() }} />
    </InputGroup>
  )
}

/** 下拉筛选：第一项是“全部”（值为空）。 */
function FilterSelect({ label, value, options, onChange, className }: {
  label: string
  value: string
  options: readonly { value: string; label: string }[]
  onChange: (v: string) => void
  className?: string
}) {
  const items = [{ value: "", label: `全部${label}` }, ...options]
  return (
    <Select value={value} onValueChange={(v) => onChange(String(v ?? ""))} items={items}>
      <SelectTrigger className={className ?? "w-[calc(50%-0.25rem)] sm:w-32"} aria-label={label}><SelectValue /></SelectTrigger>
      <SelectContent>{items.map((o) => <SelectItem key={o.value || "all"} value={o.value}>{o.label}</SelectItem>)}</SelectContent>
    </Select>
  )
}

/** 管理员下拉选平台时用：程序里全部插件的平台（名字、显示名），按插件的先后。 */
function usePlatforms(admin: boolean) {
  const [list, setList] = React.useState<{ value: string; label: string }[]>([])
  React.useEffect(() => {
    if (!admin) return
    let live = true
    api.plugins().then((p) => {
      if (live) setList(p.plugins.flatMap((x) => x.platforms.map((pf) => ({ value: pf.name, label: pf.title }))))
    }).catch(() => undefined)
    return () => { live = false }
  }, [admin])
  return list
}

type Result = { key: string; filter: RequestFilter; page: RequestPage; rows: RequestRow[]; error: string }

/**
 * 请求记录（照 sub2api 的使用记录：views/admin/UsageView.vue、components/admin/usage/UsageTable.vue）：
 * 顶上合计和性能数字格；一排筛选（时间、用户、Key、账号、模型、平台、结果、状态码）；表格能藏列，按时间倒序；
 * 点一行弹窗看详情。筛选条件都在地址里。普通用户只看自己的，没有用户、账号、平台这几样。
 */

/** 查失败时的空合计。 */
const noTokens: Tokens = { input: 0, cache_read: 0, cache_write: 0, output: 0, total: 0, hit_rate: null }
const noPerformance: Performance = {
  ttft_ms: { avg: null, p50: null, p95: null, samples: 0 },
  duration_ms: { avg: null, p50: null, p95: null, samples: 0 },
  avg_tps: null,
  avg_decode_tps: null,
  decode_tps_samples: 0,
}

export function RequestsPage() {
  const { admin, expire, refresh } = useSession()
  const { query } = useLocation()
  const f = readFilters(query)
  const set = React.useCallback((patch: Partial<Filters>) => {
    navigate(writeFilters({ ...readFilters(new URLSearchParams(window.location.search)), ...patch }), true)
  }, [])
  const commit = React.useMemo(() => Object.fromEntries(textKeys.map((k) => [k, (v: string) => set({ [k]: v })])) as Record<(typeof textKeys)[number], (v: string) => void>, [set])
  const platforms = usePlatforms(admin)
  const [view, setView] = useStored<{ hidden: string[] }>("rosetta.requests.view", { hidden: [] })
  const hidden = view.hidden
  const [tick, setTick] = React.useState(0)
  const [open, setOpen] = React.useState<RequestRow | null>(null)

  const apiFilter = toApi(f, admin)
  /** 这次要查什么：条件变了或点了刷新，它就变，从第一页重新查。 */
  const queryKey = JSON.stringify({ f, tick, refresh })
  const [result, setResult] = React.useState<Result | null>(null)
  const [more, setMore] = React.useState(false)
  const current = result?.key === queryKey ? result : null
  const loading = !current || more

  const fail = React.useCallback((err: unknown) => {
    if (err instanceof AuthError) expire(err.message)
    return err instanceof Error ? err.message : String(err)
  }, [expire])

  const filterJson = JSON.stringify(apiFilter)
  React.useEffect(() => {
    const filter = JSON.parse(filterJson) as RequestFilter
    let live = true
    api.requests(filter).then((page) => {
      if (live) setResult({ key: queryKey, filter, page, rows: page.requests, error: "" })
    }).catch((err: unknown) => {
      if (live) setResult({ key: queryKey, filter, page: { requests: [], next_cursor: null, summary: { requests: 0, success_rate: null, avg_duration_ms: null, performance: noPerformance, tokens: noTokens } }, rows: [], error: fail(err) })
    })
    return () => { live = false }
    // filterJson 跟着 queryKey 变（“近 1 小时”的 from 每次重算，不能单独当依赖）。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [queryKey, fail])

  const loadMore = async () => {
    if (!current?.page.next_cursor) return
    const start = current
    setMore(true)
    try {
      const page = await api.requests(start.filter, start.page.next_cursor ?? undefined, 50, false)
      setResult((cur) => cur?.key === start.key ? { ...cur, page: { ...page, summary: cur.page.summary }, rows: [...cur.rows, ...page.requests] } : cur)
    } catch (err) {
      const message = fail(err)
      setResult((cur) => cur?.key === start.key ? { ...cur, error: message } : cur)
    } finally {
      setMore(false)
    }
  }

  const visible = requestColumns.filter((c) => (admin || !("admin" in c)) && !hidden.includes(c.id)).map((c) => c.id as string)
  const cols = columns().filter((c) => visible.includes(c.id ?? ""))
  const rows = current?.rows ?? []
  const sum = current?.page.summary
  const custom = f.from || f.to
  const filtered = textKeys.some((k) => f[k]) || selectKeys.some((k) => f[k]) || custom

  return (
    <>
      <PageHeader title="请求记录" actions={<Button variant="outline" size="sm" onClick={() => setTick((n) => n + 1)}><RefreshCwIcon data-icon="inline-start" />刷新</Button>} />

      <div className="grid grid-cols-2 gap-4 md:grid-cols-3 xl:grid-cols-5">
        <StatCard label="请求数" loading={!sum && loading} value={sum ? formatCount(sum.requests) : "—"} />
        <StatCard label="成功率" loading={!sum && loading} value={sum ? formatRate(sum.success_rate) : "—"} />
        <StatCard label="平均耗时" loading={!sum && loading} value={sum?.avg_duration_ms != null ? formatDuration(sum.avg_duration_ms) : "—"} />
        <StatCard label="首字 P50" loading={!sum && loading} value={sum?.performance.ttft_ms.p50 != null ? formatDuration(sum.performance.ttft_ms.p50) : "—"} />
        <StatCard label="首字 P95" loading={!sum && loading} value={sum?.performance.ttft_ms.p95 != null ? formatDuration(sum.performance.ttft_ms.p95) : "—"} />
        <StatCard label="整体速度" loading={!sum && loading} value={formatTPS(sum?.performance.avg_tps)} />
        <StatCard label="生成速度（估算）" loading={!sum && loading} value={formatTPS(sum?.performance.avg_decode_tps)} />
        <StatCard label="Token" loading={!sum && loading} value={sum ? formatCount(sum.tokens.total) : "—"} />
        <StatCard label="缓存命中率" loading={!sum && loading} value={sum ? formatRate(sum.tokens.hit_rate, 1) : "—"} />
      </div>

      <div className="flex flex-col gap-4">
        <Toolbar end={<ColumnsMenu columns={requestColumns.filter((c) => admin || !("admin" in c))} hidden={hidden} onChange={(h) => setView({ hidden: h })} />}>
          {custom ? (
            <Button variant="secondary" onClick={() => set({ from: "", to: "" })} aria-label="清除时间段">
              {formatShort(f.from || null)} – {f.to ? formatShort(f.to).slice(6) : "现在"}<XIcon data-icon="inline-end" />
            </Button>
          ) : (
            <Select value={f.range} onValueChange={(v) => set({ range: v as RangeKey })} items={ranges.map((r) => ({ label: r.label, value: r.value }))}>
              <SelectTrigger className="w-[calc(50%-0.25rem)] sm:w-32" aria-label="时间范围"><SelectValue /></SelectTrigger>
              <SelectContent>{ranges.map((r) => <SelectItem key={r.value} value={r.value}>{r.label}</SelectItem>)}</SelectContent>
            </Select>
          )}
          {admin ? <FilterInput label="用户" value={f.user} onCommit={commit.user} className="w-[calc(50%-0.25rem)] sm:w-28" /> : null}
          <FilterInput label="Key" value={f.key} onCommit={commit.key} />
          {admin ? <FilterInput label="账号" value={f.account} onCommit={commit.account} className="w-[calc(50%-0.25rem)] sm:w-28" /> : null}
          <FilterInput label="模型" value={f.model} onCommit={commit.model} className="w-[calc(50%-0.25rem)] sm:w-44" />
          {admin ? <FilterSelect label="平台" value={f.platform} onChange={(platform) => set({ platform })} options={platforms} /> : null}
          <FilterSelect label="结果" value={f.outcome} onChange={(outcome) => set({ outcome })} options={Object.entries(outcomeText).map(([value, label]) => ({ value, label }))} />
          <FilterSelect label="方式" value={f.transport} onChange={(transport) => set({ transport })} options={(["http", "sse"] as const).map((value) => ({ value, label: transportText[value] }))} />
          <FilterInput label="状态码" value={f.status} onCommit={commit.status} className="w-[calc(50%-0.25rem)] sm:w-28" />
          {filtered ? <Button variant="ghost" onClick={() => navigate(href("/requests"), true)}><XIcon data-icon="inline-start" />清空筛选</Button> : null}
        </Toolbar>
        {current?.error ? <LoadError message={current.error} onRetry={() => setTick((n) => n + 1)} /> : null}
        <DataTable columns={cols} data={rows} rowId={(r) => String(r.seq)} loading={!current} empty="暂无请求" onRowClick={setOpen} />
        <div className="flex items-center justify-center gap-2 text-xs text-muted-foreground">
          {loading && rows.length > 0 ? <><Spinner />加载中</> : current?.page.next_cursor ? (
            <Button variant="outline" size="sm" onClick={() => void loadMore()}>加载更多</Button>
          ) : rows.length > 0 ? `共 ${rows.length} 条` : null}
        </div>
      </div>
      <RequestDetailDialog row={open} admin={admin} onOpenChange={(o) => { if (!o) setOpen(null) }} />
    </>
  )
}
