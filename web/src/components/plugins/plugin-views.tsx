import * as React from "react"
import { DownloadIcon, EllipsisIcon, InfoIcon, Trash2Icon } from "lucide-react"

import { DataTable } from "@/components/data-table"
import { HarnessTag, PlatformTag } from "@/components/plugin-tag"
import { clientOf, installable, statusText, versionOf, versionText } from "@/components/plugins/format"
import { PluginID } from "@/components/plugins/plugin-id"
import { ToneBadge } from "@/components/tone-badge"
import { Button } from "@/components/ui/button"
import { Card, CardAction, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import type { PlatformDoc, PluginState } from "@/api/client"
import { href } from "@/lib/router"
import { columnHelper, type Columns } from "@/lib/table"
import { cn } from "@/lib/utils"

/** 插件页的一行（一张卡片）：插件目录的状态，加适用平台、在用的账号（上游插件）和接的地址（客户端插件）。 */
export type PluginRow = PluginState & { platforms: PlatformDoc[]; users: string[]; paths: string[] }

/** 卡片、列表上的操作：卸载；“可安装”里的安装。 */
export type PluginActions = {
  remove: (r: PluginRow) => void
  install: (r: PluginRow) => void
}

const detailHref = (r: PluginRow) => href(`/plugins/${encodeURIComponent(r.id)}`)
/** 账号数点了去账号页：只有一个平台的插件带上这个平台（切到它的标签）。 */
const accountsHref = (r: PluginRow) => href("/accounts", r.platforms.length === 1 ? { platform: r.platforms[0].name } : {})

/** 状态徽章：生效中、安装中、卸载中、已卸载。 */
export function PluginStatus({ status }: { status: PluginState["status"] }) {
  const [text, tone] = statusText[status]
  return <ToneBadge tone={tone}>{text}</ToneBadge>
}

/** 适用平台：平台图标加平台名的 Badge，一个一个排开，放不下换行。 */
export function PlatformList({ platforms }: { platforms: PlatformDoc[] }) {
  if (!platforms.length) return <span className="text-muted-foreground">—</span>
  return <div className="flex flex-wrap gap-1.5">{platforms.map((p) => <PlatformTag key={p.name} platform={p.name} />)}</div>
}

/** 客户端插件适用的客户端：客户端标签一个一个排开，放不下换行。 */
export function HarnessList({ harnesses }: { harnesses: string[] }) {
  if (!harnesses.length) return <span className="text-muted-foreground">—</span>
  return <div className="flex flex-wrap gap-1.5" data-plugin-harnesses>{harnesses.map((h) => <HarnessTag key={h} harness={h} />)}</div>
}

/** 客户端插件接的地址：等宽字的标签，一个一个排开，放不下换行。例 POST /v1/responses。 */
export function PathList({ paths }: { paths: string[] }) {
  if (!paths.length) return <span className="text-muted-foreground">—</span>
  return (
    <div className="flex flex-wrap gap-1.5" data-plugin-paths>
      {paths.map((p) => <code key={p} className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{p}</code>)}
    </div>
  )
}

/** 客户端插件接的地址数，悬停列出全部（卡片上用；列表、详情页写全）。例“2 个地址”。 */
function PathCount({ paths }: { paths: string[] }) {
  if (!paths.length) return <span className="text-muted-foreground">—</span>
  return <span className="tabular-nums underline decoration-dotted underline-offset-4" title={paths.join("\n")} data-plugin-paths>{paths.length} 个地址</span>
}

/** 版本一栏的几样：插件自己的版本（或上传的版本号）、跑着的不是这一版时的那一版。 */
function versionParts(r: PluginState) {
  return { ...versionOf(r), running: r.running && r.running !== r.version ? versionText(r.running) : "" }
}

/** 版本（插件自己的版本）：没有可显示的版本时写“—”。 */
export function Version({ row: r }: { row: PluginState }) {
  const v = versionParts(r)
  if (!v.main && !v.running) return <span className="text-muted-foreground">—</span>
  return (
    <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5" data-plugin-version>
      {v.main ? <span className="tabular-nums">{v.main}</span> : null}
      {v.hash ? <span className="font-mono text-xs text-muted-foreground">{v.hash}</span> : null}
      {v.running ? <span className="text-xs text-muted-foreground">生效中 {v.running}</span> : null}
    </div>
  )
}

/**
 * 模拟客户端：客户端名加 client_version，后面接检查更新查到的最新版，例“Claude Code 2.1.331 · 最新 2.1.332”；
 * 落后时最新版标黄。没有客户端时不画（调用方决定写不写这一项）。
 */
export function ClientVersion({ row: r }: { row: PluginState }) {
  const c = clientOf(r)
  if (!c.text) return null
  return (
    <span className="inline-flex flex-wrap items-center gap-x-1.5 gap-y-0.5" data-plugin-client>
      <span className="tabular-nums">{c.text}</span>
      {c.latest ? (
        <span className={cn("tabular-nums", c.behind ? "font-medium text-amber-600 dark:text-amber-400" : "text-muted-foreground")} data-latest={c.behind ? "behind" : "same"}>
          · 最新 {c.latest}
        </span>
      ) : null}
    </span>
  )
}

/** 账号数：点了去账号页；悬停列出账号。 */
function Users({ row: r }: { row: PluginRow }) {
  return <a className="tabular-nums hover:underline" href={accountsHref(r)} title={r.users.join("、")}>{r.users.length}</a>
}

/** “更多”菜单：卸载。卡片和列表共用。 */
function PluginMenu({ row: r, act }: { row: PluginRow; act: PluginActions }) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="outline" size="sm" aria-label={`${r.name} 的更多操作`} />}>
        <EllipsisIcon data-icon="inline-start" />更多
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-32">
        <DropdownMenuItem variant="destructive" disabled={r.removed} onClick={() => act.remove(r)}><Trash2Icon />卸载</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/** 行尾的操作：已装的是“详情”和“更多”；可安装的是“安装”。 */
function Actions({ row: r, act }: { row: PluginRow; act: PluginActions }) {
  if (installable(r)) {
    return <Button variant="outline" size="sm" onClick={() => act.install(r)}><DownloadIcon data-icon="inline-start" />安装</Button>
  }
  return (
    <>
      <Button variant="outline" size="sm" nativeButton={false} render={<a href={detailHref(r)} />}><InfoIcon data-icon="inline-start" />详情</Button>
      <PluginMenu row={r} act={act} />
    </>
  )
}

/** 卡片里的一项：左边名称（灰色），右边内容。 */
function Row({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <>
      <dt className="leading-6 text-muted-foreground">{label}</dt>
      <dd className="flex min-h-6 min-w-0 items-center">{children}</dd>
    </>
  )
}

/**
 * 一个插件的卡片（shadcn Card，和账号卡片同一套）：标题是名称，右上角状态；下面一行 Plugin ID（等宽、能复制），再下面描述；
 * 正文：上游插件是适用平台、版本、模拟客户端（有才写）、账号数；客户端插件标题下一排适用客户端，正文是“N 个地址”（悬停看全部）、版本。
 * 底部“详情”和“更多”。
 * 可安装的插件没有账号数，底部是“安装”。
 */
export function PluginCard({ row: r, act }: { row: PluginRow; act: PluginActions }) {
  const ready = !installable(r)
  const client = r.kind === "client"
  return (
    <Card className="min-w-0" data-plugin={r.id}>
      <CardHeader>
        <CardTitle className="truncate">
          {ready ? <a className="hover:underline" href={detailHref(r)}>{r.name}</a> : r.name}
        </CardTitle>
        <CardAction><PluginStatus status={r.status} /></CardAction>
        <PluginID id={r.id} />
        {ready && client ? <div className="pt-1"><HarnessList harnesses={r.harnesses} /></div> : null}
        {r.note ? <CardDescription className="line-clamp-2 pt-1">{r.note}</CardDescription> : null}
      </CardHeader>
      <CardContent className="flex-1">
        <dl className="grid grid-cols-[4.5rem_minmax(0,1fr)] gap-x-3 gap-y-2 border-t pt-4 text-sm">
          {ready && client ? <Row label="地址"><PathCount paths={r.paths} /></Row> : null}
          {ready && !client ? <Row label="适用平台"><PlatformList platforms={r.platforms} /></Row> : null}
          <Row label="版本"><Version row={r} /></Row>
          {r.client ? <Row label="模拟"><ClientVersion row={r} /></Row> : null}
          {ready && !client ? <Row label="账号数"><Users row={r} /></Row> : null}
        </dl>
      </CardContent>
      <CardFooter className="gap-1.5">
        <Actions row={r} act={act} />
      </CardFooter>
    </Card>
  )
}

const col = columnHelper<PluginRow>()

/**
 * 列表布局的列：名称（下面一行 Plugin ID）、描述，上游插件接着是适用平台、版本、模拟客户端（没有客户端的空着）、账号数，
 * 客户端插件接着是适用客户端、地址、版本；最后状态、操作。
 */
function columns(kind: PluginState["kind"], act: PluginActions): Columns<PluginRow> {
  const middle: Columns<PluginRow> = kind === "client" ? [
    col.display({ id: "harnesses", header: "适用客户端", meta: { className: "max-w-80 whitespace-normal" }, cell: ({ row }) => <HarnessList harnesses={row.original.harnesses} /> }),
    col.display({ id: "paths", header: "地址", meta: { className: "max-w-96 whitespace-normal" }, cell: ({ row }) => <PathList paths={row.original.paths} /> }),
    col.display({ id: "version", header: "版本", cell: ({ row }) => <Version row={row.original} /> }),
  ] : [
    col.display({ id: "platforms", header: "适用平台", meta: { className: "max-w-80 whitespace-normal" }, cell: ({ row }) => <PlatformList platforms={row.original.platforms} /> }),
    col.display({ id: "version", header: "版本", cell: ({ row }) => <Version row={row.original} /> }),
    col.display({ id: "client", header: "模拟客户端", cell: ({ row }) => <ClientVersion row={row.original} /> }),
    col.display({
      id: "users", header: "账号数", meta: { className: "text-right" },
      cell: ({ row }) => installable(row.original) ? <span className="text-muted-foreground">—</span> : <Users row={row.original} />,
    }),
  ]
  return [
    col.accessor("name", {
      header: "名称",
      cell: ({ row }) => (
        <div className="flex flex-col items-start gap-1 py-1">
          {installable(row.original) ? <span className="font-medium">{row.original.name}</span>
            : <a className="font-medium hover:underline" href={detailHref(row.original)}>{row.original.name}</a>}
          <PluginID id={row.original.id} />
        </div>
      ),
    }),
    col.accessor("note", { header: () => <span className="whitespace-nowrap">描述</span>, meta: { className: "max-w-72 whitespace-normal text-muted-foreground" }, cell: ({ getValue }) => getValue() || "—" }),
    ...middle,
    col.display({ id: "status", header: "状态", cell: ({ row }) => <PluginStatus status={row.original.status} /> }),
    col.display({
      id: "actions",
      header: () => <span className="sr-only">操作</span>,
      meta: { className: "w-44 text-right" },
      cell: ({ row }) => <div className="flex justify-end gap-1.5"><Actions row={row.original} act={act} /></div>,
    }),
  ]
}

/** 列表布局：和账号列表同一个 DataTable。每行带 data-plugin（插件编号）。kind 定列（客户端插件、上游插件的列不同）。 */
export function PluginTable({ kind, rows, loading, act, empty = "暂无插件" }: {
  kind: PluginState["kind"]
  rows: PluginRow[]
  loading: boolean
  act: PluginActions
  empty?: string
}) {
  const cols = React.useMemo(() => columns(kind, act), [kind, act])
  return <DataTable columns={cols} data={rows} rowId={(r) => r.id} loading={loading} empty={empty} rowProps={(r) => ({ "data-plugin": r.id })} />
}
