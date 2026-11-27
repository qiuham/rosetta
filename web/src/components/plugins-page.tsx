import * as React from "react"
import { UploadIcon } from "lucide-react"
import { toast } from "sonner"

import { CardGrid, LayoutToggle, Toolbar, type Layout } from "@/components/collection"
import { ConfirmDialog } from "@/components/confirm-dialog"
import { PageHeader, SectionTitle } from "@/components/page-header"
import { PluginDetailPage } from "@/components/plugins/plugin-detail"
import { PluginCard, PluginTable, type PluginActions, type PluginRow } from "@/components/plugins/plugin-views"
import { StatusBar } from "@/components/plugins/status-bar"
import { UploadDialog } from "@/components/plugins/upload-dialog"
import { LoadError } from "@/components/states"
import { Button } from "@/components/ui/button"
import { api, type Plugins } from "@/api/client"
import { useGuard, useLoad } from "@/hooks/use-load"
import { useStored } from "@/hooks/use-stored"
import { useLocation } from "@/lib/router"
import { setPlugins } from "@/lib/vendor"
import { conflictText, existsOf, installable } from "@/components/plugins/format"

/** 卸载、安装的确认：插件编号和名称。 */
type Action = { kind: "remove" | "install"; id: string; name: string } | null

/** 插件和插件详情两级：/plugins 是列表，/plugins/<插件编号> 是详情。 */
export function PluginsPage() {
  const { path } = useLocation()
  const id = decodeURIComponent(path.split("/")[2] ?? "")
  return id ? <PluginDetailPage id={id} /> : <PluginList />
}

/**
 * 第一级：插件管理（参考 VS Code 扩展、Grafana 插件页的信息结构：已安装 + 可安装），和账号页同一套布局：
 * 页顶右边“安装插件”（上传），工具条右边卡片 / 列表切换（记在浏览器里 rosetta.plugins.view，默认卡片）。
 * 顶上只在出错时有提示条。
 *   - 已安装：每个插件名称、Plugin ID、描述、适用平台、版本、账号数、状态；详情、“更多”里卸载。
 *   - 可安装：卸载了的、随程序带的插件，点“安装”装上（同上传，等后台安装）。上传的卸载了就没了，要再上传。
 * 随程序带的和上传的一视同仁，不标来源（用户 11-27 定）。更新插件也用“安装插件”：同类型的插件已装时问“替换 X？”。
 */
function PluginList() {
  const guard = useGuard()
  const plugins = useLoad(api.plugins)
  const compile = useLoad(React.useCallback(() => api.compile().catch(() => null), []))
  const config = useLoad(api.config)
  const [view, setView] = useStored<{ layout: Layout }>("rosetta.plugins.view", { layout: "cards" })
  const [action, setAction] = React.useState<Action>(null)
  const [uploadOpen, setUploadOpen] = React.useState(false)
  const [replacing, setReplacing] = React.useState<{ file: File; title: string } | null>(null)
  const data = plugins.data
  React.useEffect(() => { if (data) setPlugins(data.plugins, data.platforms) }, [data])
  const reload = () => {
    plugins.reload()
    compile.reload()
    config.reload()
  }
  // 有插件在等编译、换进程时，每 3 秒刷新一次。
  const busy = data?.states.some((s) => s.status === "pending" || s.status === "removing") || compile.data?.state === "building" || compile.data?.state === "handoff"
  React.useEffect(() => {
    if (!busy) return
    const t = window.setInterval(() => {
      plugins.reload()
      compile.reload()
    }, 3000)
    return () => window.clearInterval(t)
  }, [busy, plugins, compile])

  const act = React.useMemo<PluginActions>(() => ({
    remove: (r) => setAction({ kind: "remove", id: r.id, name: r.name }),
    install: (r) => setAction({ kind: "install", id: r.id, name: r.name }),
  }), [])
  const all = data ? rowsOf(data) : []
  const rows = all.filter((r) => !installable(r))
  const available = all.filter(installable)
  const loading = plugins.loading && !data
  return (
    <>
      <PageHeader
        title="插件"
        actions={<Button size="sm" onClick={() => setUploadOpen(true)}><UploadIcon data-icon="inline-start" />安装插件</Button>}
      />
      <StatusBar compile={compile.data ?? null} config={config.data} />
      {plugins.error ? <LoadError message={plugins.error} onRetry={reload} /> : null}
      <div className="flex flex-col gap-4">
        <Toolbar end={<LayoutToggle value={view.layout} onChange={(layout) => setView({ layout })} />} />
        {view.layout === "cards" ? (
          <CardGrid loading={loading}>
            {rows.map((r) => <PluginCard key={r.id} row={r} act={act} />)}
          </CardGrid>
        ) : (
          <PluginTable rows={rows} loading={loading} act={act} />
        )}
      </div>
      {available.length ? (
        <section className="flex flex-col gap-4" data-section="installable">
          <SectionTitle title="可安装" />
          {view.layout === "cards" ? (
            <CardGrid>{available.map((r) => <PluginCard key={r.id} row={r} act={act} />)}</CardGrid>
          ) : (
            <PluginTable rows={available} loading={false} act={act} />
          )}
        </section>
      ) : null}

      <UploadDialog open={uploadOpen} onOpenChange={setUploadOpen} title="安装插件" accept=".zip,.tar.gz,.tgz"
        description="支持 .zip、.tar.gz，仅装可信插件"
        onUpload={async (f) => {
          try {
            const v = await guard(() => api.uploadPlugin(f, false))
            toast.success(`已上传 ${v.title}，正在安装`)
            reload()
          } catch (err) {
            const ex = existsOf(err)
            if (!ex) throw err
            setReplacing({ file: f, title: ex })
          }
        }} />
      <ConfirmDialog open={replacing !== null} onOpenChange={(o) => { if (!o) setReplacing(null) }}
        title={`替换 ${replacing?.title ?? ""}？`} confirmText="替换"
        description="将覆盖已安装的版本"
        onConfirm={async () => {
          await guard(() => api.uploadPlugin(replacing!.file, true))
          toast.success(`已替换 ${replacing!.title}，正在安装`)
          reload()
        }} />
      <ConfirmDialog open={action?.kind === "remove"} onOpenChange={(o) => { if (!o) setAction(null) }}
        title={`卸载 ${action?.name ?? ""}？`} confirmText="卸载"
        description="有账号在用时不能卸载"
        onConfirm={async () => {
          try {
            await guard(() => api.removePlugin(action!.id))
          } catch (err) {
            throw new Error(conflictText(err))
          }
          toast.success(`正在卸载 ${action!.name}`)
          reload()
        }} />
      <ConfirmDialog open={action?.kind === "install"} onOpenChange={(o) => { if (!o) setAction(null) }}
        title={`安装 ${action?.name ?? ""}？`} confirmText="安装"
        onConfirm={async () => {
          await guard(() => api.installPlugin(action!.id))
          toast.success(`正在安装 ${action!.name}`)
          reload()
        }} />
    </>
  )
}

/** 列表的行：插件目录的状态为主（没有插件管理时按编进程序的插件列），加上适用平台和在用的账号。 */
function rowsOf(d: Plugins): PluginRow[] {
  const states = d.states.length > 0 ? d.states : d.plugins.map((p) => ({
    id: p.id, name: p.name, note: p.note, version: "preset", running: "preset", removed: false, status: "active" as const,
    plugin_version: "1.0.0", client: "", client_version: "", latest: "",
  }))
  return states.map((s) => ({ ...s, platforms: d.plugins.find((p) => p.id === s.id)?.platforms ?? [], users: d.in_use[s.id] ?? [] }))
}
