import { CircleAlertIcon } from "lucide-react"

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import type { CompileStatus, ConfigStatus } from "@/api/client"

/**
 * 插件页顶上的出错提示：只在出错时显示，正常和进行中不显示（编译、加载是后台过程，状态列写“安装中”）。
 * 例：“安装失败：…” / “配置文件有误：…”。
 */
export function StatusBar({ compile, config }: { compile: CompileStatus | null; config: ConfigStatus | null }) {
  const failed = compile?.state === "failed" ? compile.last_error || "原因未知" : ""
  if (!failed && !config?.last_error) return null
  return (
    <div className="flex flex-col gap-2">
      {failed ? (
        <Alert variant="destructive">
          <CircleAlertIcon />
          <AlertTitle>安装失败</AlertTitle>
          <AlertDescription className="font-mono text-xs break-words whitespace-pre-wrap">{failed}</AlertDescription>
        </Alert>
      ) : null}
      {config?.last_error ? (
        <Alert variant="destructive">
          <CircleAlertIcon />
          <AlertTitle>配置文件有误</AlertTitle>
          <AlertDescription className="font-mono text-xs break-words whitespace-pre-wrap">{config.last_error}</AlertDescription>
        </Alert>
      ) : null}
    </div>
  )
}
