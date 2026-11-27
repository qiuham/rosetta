import * as React from "react"
import { ActivityIcon, EllipsisVerticalIcon, PlusIcon, SearchIcon, TerminalIcon, Trash2Icon, UserRoundPenIcon } from "lucide-react"
import { toast } from "sonner"

import { Toolbar } from "@/components/collection"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { DataTable } from "@/components/data-table"
import { CreateKeyDialog, MoveKeyDialog } from "@/components/key-dialogs"
import { UseKeyDialog } from "@/components/key-usage"
import { PageHeader } from "@/components/page-header"
import { LoadError } from "@/components/states"
import { ToneBadge } from "@/components/tone-badge"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { useGuard, useLoad } from "@/hooks/use-load"
import { TokenCell } from "@/components/requests/cells"
import { api, unassignedUser, type CreateKey, type KeyItem, type Tokens } from "@/api/client"
import { formatShort } from "@/lib/format"
import { href, navigate, useLocation } from "@/lib/router"
import { useSession } from "@/lib/session"
import { columnHelper, type Columns } from "@/lib/table"

const col = columnHelper<KeyItem>()

const noTokens = new Map<string, Tokens>()

/** Key 那一格：打码的 key。库里只存 key 的 sha256，原文拿不回来，只在新建时显示一次。 */
function SecretCell({ item }: { item: KeyItem }) {
  return <span className="font-mono text-xs text-muted-foreground">{item.masked || "••••••"}</span>
}

type Actions = { use: (k: KeyItem) => void; move: (k: KeyItem) => void; remove: (k: KeyItem) => void }

/** tokens 是每个 key 近 7 天的 token 和命中率（/stats?by=key&range=7d）；没用过的 key 没有。 */
function columns(admin: boolean, act: Actions, tokens: Map<string, Tokens>): Columns<KeyItem> {
  const dim = (s: React.ReactNode) => <span className="text-muted-foreground tabular-nums">{s}</span>
  return [
    col.accessor("name", { header: "名称", cell: ({ getValue }) => <span className="font-medium">{getValue()}</span> }),
    ...(admin ? [col.accessor("user", {
      header: "用户",
      cell: ({ getValue }) => getValue() === unassignedUser ? <ToneBadge tone="yellow">未分配</ToneBadge>
        : <a className="underline-offset-4 hover:underline" href={href("/keys", { user: getValue() })}>{getValue()}</a>,
    })] : []),
    col.display({ id: "secret", header: "密钥", cell: ({ row }) => <SecretCell item={row.original} /> }),
    col.accessor("created_at", { header: "创建时间", cell: ({ getValue }) => dim(formatShort(getValue())) }),
    col.display({
      id: "tokens", header: () => <span className="block text-right">7 天 Token</span>, meta: { className: "text-right whitespace-nowrap" },
      cell: ({ row }) => <TokenCell tokens={tokens.get(row.original.name) ?? null} />,
    }),
    col.display({
      id: "actions",
      header: () => <span className="sr-only">操作</span>,
      meta: { className: "w-10 text-right" },
      cell: ({ row }) => (
        <DropdownMenu>
          <DropdownMenuTrigger render={<Button variant="ghost" size="icon-sm" aria-label={`密钥 ${row.original.name} 的操作`} />}><EllipsisVerticalIcon /></DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="min-w-36">
            <DropdownMenuItem onClick={() => act.use(row.original)}><TerminalIcon />使用密钥</DropdownMenuItem>
            <DropdownMenuItem render={<a href={href("/requests", { key: row.original.name })} />}><ActivityIcon />请求记录</DropdownMenuItem>
            {admin ? <DropdownMenuItem onClick={() => act.move(row.original)}><UserRoundPenIcon />分配用户</DropdownMenuItem> : null}
            <DropdownMenuSeparator />
            <DropdownMenuItem variant="destructive" onClick={() => act.remove(row.original)}><Trash2Icon />删除</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      ),
    }),
  ]
}

/**
 * Key 页。管理员看全部（能按用户筛：/keys?user=bob），能给任何人建、分配、删；
 * 普通用户是“我的 Key”，只看自己的，能建、删；key 原文只在新建时显示一次。
 */
export function KeysPage() {
  const guard = useGuard()
  const { admin, name: me } = useSession()
  const { query } = useLocation()
  const userFilter = admin ? query.get("user") ?? "" : ""
  // 用户列表只有管理员能读；普通用户的 key 只能归自己。
  const load = React.useCallback(async () => {
    const [keys, users, byKey] = await Promise.all([api.keys(), admin ? api.users() : Promise.resolve(null),
      api.stats({ range: "7d", by: "key", limit: 1000 })])
    return {
      keys: keys.keys, users: users ? users.users.map((u) => u.name) : [me],
      tokens: new Map(byKey.rows.filter((r) => r.counts.tokens.total > 0).map((r) => [r.key, r.counts.tokens])),
    }
  }, [admin, me])
  const { data, error, loading, reload } = useLoad(load)
  const [q, setQ] = React.useState("")
  const [round, setRound] = React.useState(0)
  const [creating, setCreating] = React.useState(false)
  const [moving, setMoving] = React.useState<KeyItem | null>(null)
  const [deleting, setDeleting] = React.useState<KeyItem | null>(null)
  const [using, setUsing] = React.useState<KeyItem | null>(null)
  const tokens = data?.tokens ?? noTokens
  const cols = React.useMemo(() => columns(admin, { use: setUsing, move: (k) => { setRound((n) => n + 1); setMoving(k) }, remove: setDeleting }, tokens), [admin, tokens])

  const all = data?.keys ?? []
  const shown = all.filter((k) => (!userFilter || k.user === userFilter) && (!q.trim() || k.name.toLowerCase().includes(q.trim().toLowerCase())))
  const owners = data?.users.filter((u) => u !== unassignedUser) ?? []
  const unassigned = all.filter((k) => k.user === unassignedUser).length

  const create = async (b: CreateKey) => {
    const k = await guard(() => api.addKey(b))
    reload()
    return k
  }
  const move = async (user: string) => {
    if (!moving) return
    await guard(() => api.setKeyUser(moving.name, user))
    toast.success(`${moving.name} 已分配给 ${user}`)
    reload()
  }
  const remove = async () => {
    if (!deleting) return
    await guard(() => api.deleteKey(deleting.name))
    toast.success(`已删除 ${deleting.name}`)
    reload()
  }
  const userItems = [{ value: "", label: "全部用户" }, ...(data?.users ?? []).map((u) => ({ value: u, label: u === unassignedUser ? "未分配" : u }))]
  return (
    <>
      <PageHeader
        title="API 密钥"
        description={data ? [`${all.length} 个`, admin && unassigned ? `${unassigned} 个未分配` : ""].filter(Boolean).join(" · ") : null}
        actions={<Button size="sm" onClick={() => { setRound((n) => n + 1); setCreating(true) }}><PlusIcon data-icon="inline-start" />创建密钥</Button>}
      />
      <div className="flex flex-col gap-4">
        <Toolbar>
          <InputGroup className="w-full sm:w-72">
            <InputGroupAddon><SearchIcon /></InputGroupAddon>
            <InputGroupInput aria-label="搜索密钥" placeholder="搜索" value={q} onChange={(e) => setQ(e.target.value)} />
          </InputGroup>
          {admin ? (
            <Select value={userFilter} onValueChange={(v) => navigate(href("/keys", { user: String(v ?? "") }), true)} items={userItems}>
              <SelectTrigger className="w-full sm:w-36" aria-label="用户"><SelectValue /></SelectTrigger>
              <SelectContent>{userItems.map((u) => <SelectItem key={u.value || "all"} value={u.value}>{u.label}</SelectItem>)}</SelectContent>
            </Select>
          ) : null}
        </Toolbar>
        {error ? <LoadError message={error} onRetry={reload} /> : null}
        <DataTable columns={cols} data={shown} rowId={(k) => k.name} loading={loading && !data} empty={all.length ? "没有匹配的密钥" : "暂无 API 密钥"} />
      </div>
      <CreateKeyDialog key={`c${round}`} open={creating} onOpenChange={setCreating} users={admin ? owners : [me]}
        user={admin ? (userFilter && userFilter !== unassignedUser ? userFilter : me) : me} onCreate={create} />
      <MoveKeyDialog key={`m${round}`} open={moving !== null} onOpenChange={(open) => { if (!open) setMoving(null) }}
        keyName={moving?.name ?? ""} current={moving?.user ?? ""} users={owners} onMove={move} />
      <UseKeyDialog key={`u${using?.name ?? ""}`} open={using !== null} onOpenChange={(open) => { if (!open) setUsing(null) }} keyName={using?.name ?? ""} />
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(open) => { if (!open) setDeleting(null) }}
        title={`删除 ${deleting?.name ?? ""}？`}
        description="删除后立即失效"
        confirmText="删除"
        onConfirm={remove}
      />
    </>
  )
}
