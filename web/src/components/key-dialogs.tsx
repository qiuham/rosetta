import * as React from "react"
import { CheckIcon, CopyIcon } from "lucide-react"
import { toast } from "sonner"

import { KeyUsage } from "@/components/key-usage"
import { Segmented } from "@/components/segmented"
import { Field, FieldLabel } from "@/components/ui/field"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { InputGroup, InputGroupAddon, InputGroupButton, InputGroupInput } from "@/components/ui/input-group"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Spinner } from "@/components/ui/spinner"
import type { CreateKey, NewKey } from "@/api/client"

/** 选用户的下拉。 */
function UserSelect({ users, value, onChange }: { users: string[]; value: string; onChange: (v: string) => void }) {
  return (
    <Select value={value} onValueChange={(v) => onChange(String(v ?? ""))} items={users.map((u) => ({ label: u, value: u }))}>
      <SelectTrigger className="w-full" aria-label="用户"><SelectValue placeholder="请选择用户" /></SelectTrigger>
      <SelectContent>{users.map((u) => <SelectItem key={u} value={u}>{u}</SelectItem>)}</SelectContent>
    </Select>
  )
}

/** 表单对话框共用的忙、错误、提交。 */
function useSubmit(run: () => Promise<void>) {
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState("")
  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    setBusy(true)
    setError("")
    try {
      await run()
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  return { busy, error, submit }
}

/** 复制一段字到剪贴板，按钮变成对勾。 */
export function CopyButton({ text, label = "复制" }: { text: string | (() => Promise<string>); label?: string }) {
  const [done, setDone] = React.useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(typeof text === "string" ? text : await text())
      setDone(true)
      toast.success("已复制")
      window.setTimeout(() => setDone(false), 1500)
    } catch (err) {
      toast.error(err instanceof Error && err.message ? err.message : "复制失败")
    }
  }
  return <InputGroupButton size="icon-xs" aria-label={label} onClick={() => void copy()}>{done ? <CheckIcon /> : <CopyIcon />}</InputGroupButton>
}

/** 新 key 的明文，带复制按钮，下面是怎么用（填好了明文）。只显示这一次：关了以后网页再也拿不到它。 */
function ShowNewKey({ created, onClose }: { created: NewKey; onClose: () => void }) {
  return (
    <div className="grid min-w-0 gap-4">
      <DialogHeader>
        <DialogTitle>API 密钥创建成功</DialogTitle>
        <DialogDescription>{created.name} · {created.user} · 关闭后无法再次查看</DialogDescription>
      </DialogHeader>
      <InputGroup>
        <InputGroupInput readOnly value={created.key} className="font-mono text-xs" onFocus={(e) => e.currentTarget.select()} aria-label="新密钥" />
        <InputGroupAddon align="inline-end"><CopyButton text={created.key} /></InputGroupAddon>
      </InputGroup>
      <KeyUsage secret={created.key} />
      <DialogFooter><Button onClick={onClose}>完成</Button></DialogFooter>
    </div>
  )
}

/** 自己输入的密钥的写法（同后端 store.CheckCustomKey，照 sub2api ValidateCustomKey）：没问题回空串。 */
function customKeyProblem(key: string) {
  if (key.length < 16) return "至少 16 个字符"
  if (!/^[A-Za-z0-9_-]+$/.test(key)) return "只能包含字母、数字、_ -"
  return ""
}

const modes = [{ value: "auto", label: "自动生成" }, { value: "custom", label: "自定义" }] as const

/**
 * 新建 key：名字；管理员还选用户（users 只有一个人时不显示）；密钥默认由服务端生成，也可以自己输入（照 sub2api 的“自定义密钥”）。
 * 建好后显示一次明文和使用说明。每次打开前父组件换一个 key，表单从空的开始。
 */
export function CreateKeyDialog({ open, onOpenChange, users, user, onCreate }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  /** 能选的用户。普通用户只有自己。 */
  users: string[]
  /** 默认选谁。 */
  user: string
  onCreate: (b: CreateKey) => Promise<NewKey>
}) {
  const [name, setName] = React.useState("")
  const [owner, setOwner] = React.useState(user)
  const [mode, setMode] = React.useState<"auto" | "custom">("auto")
  const [custom, setCustom] = React.useState("")
  const [created, setCreated] = React.useState<NewKey | null>(null)
  const { busy, error, submit } = useSubmit(async () => {
    setCreated(await onCreate({ name: name.trim(), user: owner, ...(mode === "custom" ? { key: custom } : {}) }))
  })
  const problem = mode === "custom" && custom !== "" ? customKeyProblem(custom) : ""
  const ready = name.trim() !== "" && owner !== "" && (mode === "auto" || (custom !== "" && !problem))
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className={created ? "sm:max-w-2xl" : undefined}>
        {created ? <ShowNewKey created={created} onClose={() => onOpenChange(false)} /> : (
          <form className="grid gap-4" onSubmit={(e) => void submit(e)}>
            <DialogHeader><DialogTitle>创建密钥</DialogTitle></DialogHeader>
            {users.length > 1 ? (
              <Field>
                <FieldLabel>用户</FieldLabel>
                <UserSelect users={users} value={owner} onChange={setOwner} />
              </Field>
            ) : null}
            <Field>
              <FieldLabel htmlFor="key-name">名称</FieldLabel>
              <Input id="key-name" placeholder="bob-laptop" autoComplete="off" value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
            <div className="grid gap-2">
              <Segmented label="密钥" value={mode} onChange={setMode} options={modes} />
              {mode === "custom" ? (
                <>
                  <Input id="key-custom" aria-label="自定义密钥" className="font-mono text-xs" autoComplete="off" spellCheck={false}
                    placeholder="至少 16 个字符" value={custom} aria-invalid={problem ? true : undefined} onChange={(e) => setCustom(e.target.value)} />
                  <p className={problem ? "text-xs text-destructive" : "text-xs text-muted-foreground"}>{problem || "仅限字母、数字、_ -"}</p>
                </>
              ) : null}
            </div>
            {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
            <DialogFooter>
              <Button type="button" variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>取消</Button>
              <Button type="submit" disabled={busy || !ready}>{busy ? <Spinner data-icon="inline-start" /> : null}创建</Button>
            </DialogFooter>
          </form>
        )}
      </DialogContent>
    </Dialog>
  )
}

/** 把 key 改归到另一个用户（同 rosetta key set --user）。只有管理员。 */
export function MoveKeyDialog({ open, onOpenChange, keyName, current, users, onMove }: {
  open: boolean
  onOpenChange: (open: boolean) => void
  keyName: string
  current: string
  users: string[]
  onMove: (user: string) => Promise<void>
}) {
  const [owner, setOwner] = React.useState(current)
  const { busy, error, submit } = useSubmit(async () => {
    await onMove(owner)
    onOpenChange(false)
  })
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <form className="grid gap-4" onSubmit={(e) => void submit(e)}>
          <DialogHeader>
            <DialogTitle>分配用户</DialogTitle>
            <DialogDescription>{keyName} · 当前用户：{current}</DialogDescription>
          </DialogHeader>
          <UserSelect users={users} value={owner} onChange={setOwner} />
          {error ? <p className="text-sm break-words text-destructive">{error}</p> : null}
          <DialogFooter>
            <Button type="button" variant="outline" disabled={busy} onClick={() => onOpenChange(false)}>取消</Button>
            <Button type="submit" disabled={busy || !owner || owner === current}>{busy ? <Spinner data-icon="inline-start" /> : null}分配</Button>
          </DialogFooter>
        </form>
      </DialogContent>
    </Dialog>
  )
}
