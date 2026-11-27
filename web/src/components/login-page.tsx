import * as React from "react"
import { CheckIcon, CopyIcon, EyeIcon, EyeOffIcon, WaypointsIcon } from "lucide-react"

import { DotMatrixHero } from "@/components/login/dot-matrix-hero"
import { ThemeToggle } from "@/components/theme-toggle"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Label } from "@/components/ui/label"
import { Spinner } from "@/components/ui/spinner"

/** 库里没有管理员时显示的命令（cmd/rosetta/user.go 的 userAdd）。 */
const setupCommand = "rosetta user add <配置目录> <用户名> --admin"

/** 没有管理员（GET /setup 回 has_admin 为假）：说明怎么用命令建一个。网页不能建第一个管理员。 */
function NoAdmin() {
  const [copied, setCopied] = React.useState(false)
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(setupCommand)
      setCopied(true)
    } catch {
      setCopied(false)
    }
  }
  return (
    <div className="flex flex-col gap-4">
      <h1 className="text-2xl font-semibold tracking-tight">尚未创建管理员</h1>
      <p className="text-sm text-muted-foreground">在服务器上运行：</p>
      <div className="flex items-center gap-2 rounded-md border bg-muted/50 px-3 py-2">
        <code className="min-w-0 flex-1 truncate font-mono text-xs">{setupCommand}</code>
        <Button variant="ghost" size="icon-sm" aria-label="复制命令" onClick={() => void copy()}>{copied ? <CheckIcon /> : <CopyIcon />}</Button>
      </div>
      <p className="text-sm text-muted-foreground">创建后刷新页面</p>
    </div>
  )
}

/** 用户名、密码、登录按钮。错误写在按钮上面。 */
function LoginForm({ message, onLogin }: { message: string; onLogin: (name: string, password: string) => Promise<void> }) {
  const [name, setName] = React.useState("")
  const [password, setPassword] = React.useState("")
  const [show, setShow] = React.useState(false)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState(message)
  const submit = async (event: React.FormEvent) => {
    event.preventDefault()
    setBusy(true)
    setError("")
    try {
      await onLogin(name.trim(), password)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setBusy(false)
    }
  }
  return (
    <form className="flex flex-col gap-4" onSubmit={(e) => void submit(e)}>
      <h1 className="mb-2 text-2xl font-semibold tracking-tight">登录</h1>
      <div className="flex flex-col gap-2">
        <Label htmlFor="login-name">用户名</Label>
        <Input id="login-name" autoComplete="username" autoFocus value={name} onChange={(e) => setName(e.target.value)} />
      </div>
      <div className="flex flex-col gap-2">
        <Label htmlFor="login-password">密码</Label>
        <div className="relative">
          <Input id="login-password" type={show ? "text" : "password"} autoComplete="current-password" className="pr-10"
            value={password} onChange={(e) => setPassword(e.target.value)} />
          <Button type="button" variant="ghost" size="icon-sm" className="absolute top-1/2 right-1 -translate-y-1/2 text-muted-foreground"
            aria-label={show ? "隐藏密码" : "显示密码"} onClick={() => setShow((v) => !v)}>
            {show ? <EyeOffIcon /> : <EyeIcon />}
          </Button>
        </div>
      </div>
      {error ? <p role="alert" className="text-sm text-destructive">{error}</p> : null}
      <Button type="submit" disabled={busy}>
        {busy ? <Spinner data-icon="inline-start" /> : null}
        登录
      </Button>
      {import.meta.env.MODE === "mock" ? (
        <p className="rounded-md border border-dashed px-3 py-2 text-xs text-muted-foreground">
          模拟模式：管理员 <b>ham</b>，普通用户 <b>bob</b>，密码任意
        </p>
      ) : null}
    </form>
  )
}

/**
 * 登录页，照 CPA：宽屏左边一大片动态点阵和欢迎语，右边登录框；窄屏点阵收成顶上的横幅。
 * hasAdmin 为假时不显示登录框，改成说明怎么用命令建管理员。message 是上次被退回登录页的原因。
 */
export function LoginPage({ hasAdmin, message, onLogin }: {
  hasAdmin: boolean
  message: string
  onLogin: (name: string, password: string) => Promise<void>
}) {
  return (
    <div className="login-root flex min-h-svh bg-(--login-bg) text-(--login-text) max-md:flex-col">
      <div className="relative min-w-0 max-md:h-[clamp(200px,38svh,340px)] max-md:shrink-0 md:flex-[1.15_1_0]">
        <DotMatrixHero />
      </div>
      <div className="relative grid min-w-0 grid-rows-[auto_1fr] px-6 py-6 max-md:-mt-[clamp(200px,38svh,340px)] max-md:flex-1 md:max-w-[640px] md:min-w-[min(400px,100%)] md:flex-[1_1_0] md:px-14 md:py-10">
        <div className="relative z-10 flex items-center gap-3">
          <span className="grid size-6 place-items-center rounded-md bg-(--login-text) text-(--login-bg)"><WaypointsIcon className="size-3.5" /></span>
          <span className="flex-1 text-sm font-semibold">Rosetta</span>
          <ThemeToggle />
        </div>
        <div className="flex min-w-0 flex-col justify-center py-10 max-md:pt-[clamp(150px,30svh,290px)]">
          <div className="mx-auto w-full max-w-[360px]">
            {hasAdmin ? <LoginForm message={message} onLogin={onLogin} /> : <NoAdmin />}
          </div>
        </div>
      </div>
    </div>
  )
}
