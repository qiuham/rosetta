import * as React from "react"

import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Checkbox } from "@/components/ui/checkbox"
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Spinner } from "@/components/ui/spinner"
import { usePasswordPair } from "@/hooks/use-password-pair"
import type { User, UserChange } from "@/api/client"

/** 对话框填好的内容。新建时 name 有值；编辑时只带改了的字段。 */
export type UserForm = { name: string; change: UserChange }

/**
 * 新建或编辑用户：名字（只在新建时）、管理员（勾上而他以前不是管理员时才出现密码）、启用（只在编辑时）、备注。
 * 每次打开前父组件换一个 key，表单从 user（编辑）或空的（新建）开始。
 */
export function UserDialog({ open, onOpenChange, user, onSave }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  user: User | null
  onSave: (form: UserForm) => Promise<void>
}) {
  const [name, setName] = React.useState(user?.name ?? "")
  const [admin, setAdmin] = React.useState(user?.admin ?? false)
  const [enabled, setEnabled] = React.useState(user?.enabled ?? true)
  const [note, setNote] = React.useState(user?.note ?? "")
  const pair = usePasswordPair()
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const needPassword = admin && !user?.admin
  const change = (): UserChange => {
    const ch: UserChange = {}
    if (admin !== (user?.admin ?? false)) ch.admin = admin
    if (user && enabled !== user.enabled) ch.enabled = enabled
    if (note !== (user?.note ?? "")) ch.note = note
    if (needPassword) ch.password = pair.password
    return ch
  }
  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    setBusy(true)
    setError("")
    try {
      await onSave({ name: name.trim(), change: change() })
      onOpenChange(false)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <form className="grid gap-4" onSubmit={(e) => void submit(e)}>
          <DialogHeader>
            <DialogTitle>{user ? `编辑用户 ${user.name}` : "创建用户"}</DialogTitle>
            
          </DialogHeader>
          {user ? null : (
            <Field>
              <FieldLabel htmlFor="user-name">用户名</FieldLabel>
              <Input id="user-name" placeholder="bob" autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
          )}
          <Field>
            <FieldLabel htmlFor="user-note">备注</FieldLabel>
            <Input id="user-note" placeholder="可选" autoComplete="off" value={note} onChange={(e) => setNote(e.target.value)} />
          </Field>
          <Field orientation="horizontal">
            <Checkbox id="user-admin" checked={admin} onCheckedChange={(v) => setAdmin(v === true)} />
            <FieldLabel htmlFor="user-admin" className="font-normal">管理员</FieldLabel>
          </Field>
          {user ? (
            <Field orientation="horizontal">
              <Checkbox id="user-enabled" checked={enabled} onCheckedChange={(v) => setEnabled(v === true)} />
              <FieldLabel htmlFor="user-enabled" className="font-normal">启用</FieldLabel>
            </Field>
          ) : null}
          {user?.admin && !admin ? <p className="text-xs text-muted-foreground">保存后该用户需重新登录</p> : null}
          {needPassword ? pair.fields("user-pw") : null}
          {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
          <DialogFooter>
            <Button type="button" variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>取消</Button>
            <Button type="submit" disabled={busy || (!user && !name.trim()) || (needPassword && !pair.ready)}>
              {busy ? <Spinner data-icon="inline-start" /> : null}
              {user ? "保存" : "创建"}
            </Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
