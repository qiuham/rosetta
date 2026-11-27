import * as React from "react"
import { EllipsisVerticalIcon, KeyRoundIcon, LockKeyholeIcon, PencilIcon, PlusIcon, Trash2Icon } from "lucide-react"
import { toast } from "sonner"

import { ConfirmDialog } from "@/components/confirm-dialog"
import { DataTable } from "@/components/data-table"
import { PageHeader } from "@/components/page-header"
import { PasswordDialog } from "@/components/password-dialog"
import { LoadError } from "@/components/states"
import { ToneBadge } from "@/components/tone-badge"
import { UserDialog, type UserForm } from "@/components/user-dialog"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { useGuard, useLoad } from "@/hooks/use-load"
import { api, unassignedUser, type User } from "@/api/client"
import { formatShort, formatTime } from "@/lib/format"
import { useSession } from "@/lib/session"
import { href } from "@/lib/router"
import { columnHelper, type Columns } from "@/lib/table"

const col = columnHelper<User>()

type Actions = {
  edit: (u: User) => void
  password: (u: User) => void
  remove: (u: User) => void
}

function UserState({ user }: { user: User }) {
  if (!user.enabled) return <ToneBadge tone="dim">已停用</ToneBadge>
  if (user.locked_until) return <ToneBadge tone="red">锁定至 {formatShort(user.locked_until)}</ToneBadge>
  return <ToneBadge tone="green">正常</ToneBadge>
}

function columns(act: Actions): Columns<User> {
  return [
    col.accessor("name", {
      header: "用户名",
      cell: ({ row }) => (
        <div className="flex flex-col">
          <span className="font-medium">{row.original.name}</span>
          {row.original.note ? <span className="max-w-64 truncate text-xs text-muted-foreground" title={row.original.note}>{row.original.note}</span> : null}
        </div>
      ),
    }),
    col.accessor("admin", {
      header: "角色",
      cell: ({ row }) => row.original.admin ? <ToneBadge tone="cyan">管理员</ToneBadge>
        : row.original.name === unassignedUser ? <ToneBadge tone="yellow">未分配</ToneBadge> : <span className="text-muted-foreground">用户</span>,
    }),
    col.display({ id: "state", header: "状态", cell: ({ row }) => <UserState user={row.original} /> }),
    col.accessor("keys", {
      header: "API 密钥",
      meta: { className: "text-right" },
      cell: ({ row }) => <a className="tabular-nums underline-offset-4 hover:underline" href={href("/keys", { user: row.original.name })}>{row.original.keys}</a>,
    }),
    col.accessor("sessions", {
      header: "登录会话",
      meta: { className: "text-right tabular-nums" },
      cell: ({ row }) => row.original.admin ? row.original.sessions : <span className="text-muted-foreground">—</span>,
    }),
    col.accessor("created_at", { header: "创建时间", cell: ({ getValue }) => <span className="text-muted-foreground tabular-nums">{formatTime(getValue())}</span> }),
    col.display({
      id: "actions",
      header: () => <span className="sr-only">操作</span>,
      meta: { className: "w-10 text-right" },
      cell: ({ row }) => (
        <DropdownMenu>
          <DropdownMenuTrigger render={<Button variant="ghost" size="icon-sm" aria-label={`用户 ${row.original.name} 的操作`} />}><EllipsisVerticalIcon /></DropdownMenuTrigger>
          <DropdownMenuContent align="end" className="min-w-36">
            <DropdownMenuItem onClick={() => act.edit(row.original)}><PencilIcon />编辑</DropdownMenuItem>
            <DropdownMenuItem render={<a href={href("/keys", { user: row.original.name })} />}><KeyRoundIcon />API 密钥</DropdownMenuItem>
            {row.original.admin || row.original.can_login ? <DropdownMenuItem onClick={() => act.password(row.original)}><LockKeyholeIcon />修改密码</DropdownMenuItem> : null}
            <DropdownMenuSeparator />
            <DropdownMenuItem variant="destructive" onClick={() => act.remove(row.original)}><Trash2Icon />删除</DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      ),
    }),
  ]
}

export function UsersPage() {
  const { name: me, expire } = useSession()
  const guard = useGuard()
  const { data, error, loading, reload } = useLoad(api.users)
  const [round, setRound] = React.useState(0)
  const [editing, setEditing] = React.useState<User | null | undefined>(undefined) // undefined 关着，null 新建
  const [passwording, setPasswording] = React.useState<User | null>(null)
  const [deleting, setDeleting] = React.useState<User | null>(null)
  const open = <T,>(set: (v: T) => void) => (v: T) => { setRound((n) => n + 1); set(v) }
  const cols = React.useMemo(() => columns({ edit: open(setEditing), password: open(setPasswording), remove: setDeleting }), [])
  const users = data?.users ?? []
  const admins = users.filter((u) => u.admin).length

  const save = async ({ name, change }: UserForm) => {
    if (editing) {
      await guard(() => api.updateUser(editing.name, change))
      toast.success(`已保存 ${editing.name}`)
      if (editing.name === me && (change.admin === false || change.enabled === false)) expire("账号权限已变更，请重新登录")
    } else {
      await guard(() => api.addUser({ name, admin: change.admin ?? false, note: change.note ?? "", password: change.password ?? "" }))
      toast.success(`已添加 ${name}`)
    }
    reload()
  }
  const changePassword = async (password: string, old: string) => {
    if (!passwording) return
    if (passwording.name === me) {
      await guard(() => api.changeMyPassword({ old_password: old, password }))
      expire("密码已修改，请重新登录")
      return
    }
    await guard(() => api.changePassword(passwording.name, password))
    toast.success(`已修改 ${passwording.name} 的密码`)
    reload()
  }
  const remove = async () => {
    if (!deleting) return
    await guard(() => api.deleteUser(deleting.name))
    if (deleting.name === me) {
      expire("当前用户已删除")
      return
    }
    toast.success(`已删除 ${deleting.name}`)
    reload()
  }

  return (
    <>
      <PageHeader
        title="用户"
        description={data ? `${users.length} 个用户 · ${admins} 个管理员` : null}
        actions={
          <>
            <Button size="sm" onClick={() => open(setEditing)(null)}><PlusIcon data-icon="inline-start" />创建用户</Button>
          </>
        }
      />
      <div className="flex flex-col gap-4">
        {error ? <LoadError message={error} onRetry={reload} /> : null}
        <DataTable columns={cols} data={users} rowId={(u) => u.name} loading={loading} empty="暂无用户" />
      </div>
      <UserDialog key={`u${round}`} open={editing !== undefined} onOpenChange={(o) => { if (!o) setEditing(undefined) }} user={editing ?? null} onSave={save} />
      <PasswordDialog key={`p${round}`} open={passwording !== null} onOpenChange={(o) => { if (!o) setPasswording(null) }}
        name={passwording?.name ?? ""} self={passwording?.name === me} onSubmit={changePassword} />
      <ConfirmDialog
        open={deleting !== null}
        onOpenChange={(o) => { if (!o) setDeleting(null) }}
        title={`删除用户 ${deleting?.name ?? ""}？`}
        description={`${deleting?.keys ?? 0} 个 API 密钥一并删除，无法恢复`}
        confirmText="删除"
        onConfirm={remove}
      />
    </>
  )
}
