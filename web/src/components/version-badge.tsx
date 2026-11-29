import * as React from "react"
import { ArrowUpCircleIcon, CheckIcon, ChevronRightIcon, CopyIcon, ExternalLinkIcon, RefreshCwIcon, RotateCcwIcon } from "lucide-react"
import { toast } from "sonner"

import { Button } from "@/components/ui/button"
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Spinner } from "@/components/ui/spinner"
import { api, type Install, type ReleaseInfo, type VersionCheck } from "@/api/client"
import { formatShort } from "@/lib/format"
import { cn } from "@/lib/utils"

/** 镜像名（.github/workflows/image.yml）。Docker 部署回退时把 compose 里的镜像改成某个版本。 */
const image = "ghcr.io/qiuham/rosetta"

const installText: Record<Install, string> = { release: "程序包", docker: "Docker", source: "源码构建" }

/**
 * 侧栏 logo 旁的版本号（照 sub2api 的 VersionBadge）。管理员打开网页时查一次新版本（服务端记 20 分钟），
 * 有新版本时版本号旁加一个点；点版本号看详情：更新说明、一键更新、重启、回退（最近 3 个版本）。
 * 程序包装的能在网页上换程序；Docker 装的给 docker compose 命令；源码编的提示用 git pull。普通用户只看版本号。
 */
export function VersionBadge({ admin }: { admin: boolean }) {
  const [version, setVersion] = React.useState("")
  const [check, setCheck] = React.useState<VersionCheck | null>(null)
  const [open, setOpen] = React.useState(false)
  React.useEffect(() => {
    let live = true
    api.version().then((v) => live && setVersion(v.version)).catch(() => undefined)
    if (admin) api.checkVersion().then((c) => live && setCheck(c)).catch(() => undefined)
    return () => { live = false }
  }, [admin])
  if (!version) return null
  const dot = check?.has_update ? <span className="size-1.5 rounded-full bg-primary" aria-label="有新版本" /> : null
  if (!admin) return <span className="truncate text-xs text-muted-foreground tabular-nums">{version}</span>
  return (
    <>
      <button type="button" onClick={(e) => { e.preventDefault(); e.stopPropagation(); setOpen(true) }}
        className="flex w-fit items-center gap-1 rounded text-xs text-muted-foreground tabular-nums hover:text-foreground"
        title={check?.has_update ? `有新版本 ${check.latest}` : "版本"}>
        {version}{dot}
      </button>
      <Dialog open={open} onOpenChange={setOpen}>
        <DialogContent className="sm:max-w-lg">
          <VersionDetail check={check} version={version} onCheck={setCheck} />
        </DialogContent>
      </Dialog>
    </>
  )
}

function VersionDetail({ check, version, onCheck }: { check: VersionCheck | null; version: string; onCheck: (c: VersionCheck) => void }) {
  const [checking, setChecking] = React.useState(false)
  const [busy, setBusy] = React.useState<"" | "update" | "restart" | `rollback:${string}`>("")
  const [ready, setReady] = React.useState("") // 换好的版本，等重启
  const [error, setError] = React.useState("")
  const install = check?.install ?? "source"
  const refresh = async () => {
    setChecking(true)
    try {
      onCheck(await api.checkVersion(true))
    } catch (err) {
      toast.error(`检查更新失败：${message(err)}`)
    } finally {
      setChecking(false)
    }
  }
  const run = async (what: "update" | `rollback:${string}`) => {
    setBusy(what)
    setError("")
    try {
      const r = what === "update" ? await api.updateProgram() : await api.rollback(what.slice("rollback:".length))
      if (r.up_to_date) toast.success("已是最新版本")
      else setReady(r.version)
    } catch (err) {
      setError(message(err))
    } finally {
      setBusy("")
    }
  }
  const restart = async () => {
    setBusy("restart")
    setError("")
    try {
      await api.restart()
      // 主进程用新程序起新工作进程，就绪后旧的交班：版本号变了就刷新页面。最多等 90 秒。
      for (let i = 0; i < 45; i++) {
        await new Promise((r) => setTimeout(r, 2000))
        const v = await api.version().catch(() => null)
        if (v && v.version !== version) {
          window.location.reload()
          return
        }
      }
      setError("等了 90 秒版本号还没变：新程序可能没起来，旧程序还在跑。详情见 rosetta 日志")
    } catch (err) {
      setError(message(err))
    }
    setBusy("")
  }

  return (
    <>
      <DialogHeader>
        <DialogTitle>版本</DialogTitle>
        <DialogDescription className="tabular-nums">
          当前版本 {version} · {installText[install]}
          {check?.checked_at ? ` · ${formatShort(check.checked_at)} 检查` : ""}
        </DialogDescription>
      </DialogHeader>
      <div className="flex min-w-0 flex-col gap-4 text-sm">
        {ready ? (
          <div className="flex flex-col gap-2 rounded-lg border p-3">
            <div className="flex items-center gap-2 font-medium"><CheckIcon className="size-4 text-green-600" />已换成 {ready}，重启后生效</div>
            <p className="text-muted-foreground">重启时新进程先起来，旧进程处理完手上的请求再退出，连接不中断。</p>
            <Button size="sm" className="w-fit" disabled={busy !== ""} onClick={() => void restart()}>
              {busy === "restart" ? <><Spinner data-icon="inline-start" />正在重启…</> : <><RefreshCwIcon data-icon="inline-start" />立即重启</>}
            </Button>
          </div>
        ) : check?.has_update && check.release ? (
          <div className="flex flex-col gap-2 rounded-lg border p-3">
            <div className="flex items-center gap-2 font-medium"><ArrowUpCircleIcon className="size-4 text-primary" />有新版本 {check.latest}
              <span className="font-normal text-muted-foreground tabular-nums">{formatShort(check.release.published_at)} 发布</span></div>
            <Notes release={check.release} />
            <Upgrade install={install} busy={busy === "update"} disabled={busy !== ""} onUpdate={() => void run("update")} />
          </div>
        ) : (
          <div className="flex items-center gap-2">
            <CheckIcon className="size-4 text-green-600" />{check ? "已是最新版本" : "还没检查更新"}
            <Button variant="ghost" size="sm" className="ml-auto" disabled={checking} onClick={() => void refresh()}>
              {checking ? <Spinner data-icon="inline-start" /> : <RefreshCwIcon data-icon="inline-start" />}检查更新
            </Button>
          </div>
        )}
        {check?.warning ? <p className="text-xs text-muted-foreground">没查成：{check.warning}</p> : null}
        {error ? <p className="text-sm text-destructive">{error}</p> : null}
        {ready ? null : <Rollback install={install} busy={busy} onRollback={(v) => void run(`rollback:${v}`)} />}
      </div>
    </>
  )
}

/** 这一版改了什么（publish.sh 写的，每行“- 提交标题”），和 GitHub 上的发布页。 */
function Notes({ release }: { release: ReleaseInfo }) {
  return (
    <>
      <div className="max-h-48 overflow-y-auto rounded-md bg-muted/50 p-2 text-xs whitespace-pre-wrap">{release.notes.trim() || "暂无更新日志"}</div>
      <a href={release.url} target="_blank" rel="noreferrer" className="flex w-fit items-center gap-1 text-xs text-muted-foreground hover:text-foreground">
        查看发布<ExternalLinkIcon className="size-3" />
      </a>
    </>
  )
}

/** 怎么更新：程序包一键更新；Docker 给命令；源码编的用 git pull（照 sub2api 的 sourceModeHint）。 */
function Upgrade({ install, busy, disabled, onUpdate }: { install: Install; busy: boolean; disabled: boolean; onUpdate: () => void }) {
  if (install === "release") {
    return (
      <Button size="sm" className="w-fit" disabled={disabled} onClick={onUpdate}>
        {busy ? <><Spinner data-icon="inline-start" />正在更新…</> : <><ArrowUpCircleIcon data-icon="inline-start" />立即更新</>}
      </Button>
    )
  }
  if (install === "docker") return <Command hint="在服务器上 docker-compose.yml 所在的目录运行：" text="docker compose pull && docker compose up -d" />
  return <Command hint="源码构建请使用 git pull 更新：" text="git pull" />
}

/** 版本回退：最近 3 个比现在旧的版本。程序包能在网页上退；Docker 改镜像版本；源码编的不支持在线回退。 */
function Rollback({ install, busy, onRollback }: { install: Install; busy: string; onRollback: (version: string) => void }) {
  const [open, setOpen] = React.useState(false)
  const [versions, setVersions] = React.useState<ReleaseInfo[] | null>(null)
  const [error, setError] = React.useState("")
  const [pick, setPick] = React.useState("")
  React.useEffect(() => {
    if (!open || versions) return
    api.rollbackVersions().then((r) => setVersions(r.versions)).catch((err) => setError(message(err)))
  }, [open, versions])
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="border-t pt-3">
      <CollapsibleTrigger render={<Button variant="ghost" size="sm" className="-ml-2" />}>
        <ChevronRightIcon data-icon="inline-start" className={cn("transition-transform", open && "rotate-90")} />版本回退
      </CollapsibleTrigger>
      <CollapsibleContent className="flex flex-col gap-2 pt-2">
        {error ? <p className="text-xs text-destructive">获取版本列表失败：{error}</p>
          : !versions ? <Spinner />
          : versions.length === 0 ? <p className="text-xs text-muted-foreground">暂无可回退的版本</p>
          : (
            <>
              <p className="text-xs text-muted-foreground">选择要回退到的版本（近 3 个版本）</p>
              <div className="flex flex-wrap gap-1.5">
                {versions.map((v) => (
                  <Button key={v.version} variant={pick === v.version ? "secondary" : "outline"} size="sm" className="tabular-nums" onClick={() => setPick(v.version)}>
                    {v.version}<span className="text-muted-foreground">{formatShort(v.published_at)}</span>
                  </Button>
                ))}
              </div>
              {pick ? <RollbackTo install={install} version={pick} busy={busy === `rollback:${pick}`} disabled={busy !== ""} onRollback={() => onRollback(pick)} /> : null}
            </>
          )}
      </CollapsibleContent>
    </Collapsible>
  )
}

function RollbackTo({ install, version, busy, disabled, onRollback }: { install: Install; version: string; busy: boolean; disabled: boolean; onRollback: () => void }) {
  if (install === "release") {
    return (
      <div className="flex flex-col gap-2">
        <p className="text-xs text-muted-foreground">回退将下载所选版本并替换当前程序，完成后需重启服务</p>
        <Button size="sm" variant="outline" className="w-fit" disabled={disabled} onClick={onRollback}>
          {busy ? <><Spinner data-icon="inline-start" />正在回退…</> : <><RotateCcwIcon data-icon="inline-start" />回退到 {version}</>}
        </Button>
      </div>
    )
  }
  if (install === "docker") {
    return <Command hint={`把 docker-compose.yml 里的镜像改成 ${image}:${version.replace(/^v/, "")}，再运行：`} text="docker compose up -d" />
  }
  return <Command hint="源码构建不支持在线回退，在源码目录运行：" text={`git checkout ${version}`} />
}

/** 一条要在服务器上跑的命令，带复制按钮。 */
function Command({ hint, text }: { hint: string; text: string }) {
  const [done, setDone] = React.useState(false)
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <p className="text-xs text-muted-foreground">{hint}</p>
      <div className="flex items-center gap-1 rounded-md bg-muted/50 py-1 pr-1 pl-2">
        <code className="min-w-0 flex-1 truncate font-mono text-xs">{text}</code>
        <Button variant="ghost" size="icon-xs" aria-label="复制" onClick={() => {
          void navigator.clipboard.writeText(text).then(() => setDone(true)).catch(() => undefined)
        }}>{done ? <CheckIcon /> : <CopyIcon />}</Button>
      </div>
    </div>
  )
}

function message(err: unknown) {
  return err instanceof Error ? err.message : String(err)
}
