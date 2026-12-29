import { CircleAlertIcon } from "lucide-react"

import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert"
import { api } from "@/api/client"
import { useLoad } from "@/hooks/use-load"
import { href } from "@/lib/router"

/**
 * rosetta.yaml 加载失败时每页顶上的红色横幅：旧配置继续生效，写出错误，点进接入设置页。
 * 数据来自 GET /config 的 last_error。只给管理员看。
 */
export function ConfigBanner() {
  const { data } = useLoad(api.config)
  if (!data?.last_error) return null
  return (
    <a href={href("/settings")}>
      <Alert variant="destructive">
        <CircleAlertIcon />
        <AlertTitle>配置文件有误</AlertTitle>
        <AlertDescription className="break-words">{data.last_error}</AlertDescription>
      </Alert>
    </a>
  )
}
