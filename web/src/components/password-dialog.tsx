import * as React from "react"

import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { usePasswordPair } from "@/hooks/use-password-pair"

/**
 * 改密码。self 为真时改自己的（要输旧密码，PUT /me/password）；否则管理员改别人的（同 rosetta user passwd）。
 * 改完他的网页会话全部退出，锁也清掉。改的是自己时，之后回登录页。每次打开前父组件换一个 key，表单从空的开始。
 */
export function PasswordDialog({ open, onOpenChange, name, self, onSubmit }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  name: string
  self: boolean
  /** old 只在 self 时有值。 */
  onSubmit: (password: string, old: string) => Promise<void>
}) {
  const pair = usePasswordPair()
  const [old, setOld] = React.useState("")
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    setBusy(true)
    setError("")
    try {
      await onSubmit(pair.password, old)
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
            <DialogTitle>{self ? "修改密码" : `修改 ${name} 的密码`}</DialogTitle>
            <DialogDescription>{self ? "修改后需重新登录" : "修改后该用户需重新登录"}</DialogDescription>
          </DialogHeader>
          {self ? (
            <Field>
              <FieldLabel htmlFor="pw-old">当前密码</FieldLabel>
              <Input id="pw-old" type="password" autoComplete="current-password" value={old} onChange={(e) => setOld(e.target.value)} />
            </Field>
          ) : null}
          {pair.fields("pw")}
          {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
          <DialogFooter>
            <Button type="button" variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>取消</Button>
            <Button type="submit" disabled={busy || !pair.ready || (self && !old)}>{busy ? <Spinner data-icon="inline-start" /> : null}修改密码</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
