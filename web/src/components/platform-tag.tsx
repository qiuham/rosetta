import { KeyRoundIcon, ShieldCheckIcon } from "lucide-react"

import { Badge } from "@/components/ui/badge"
import type { AuthKind, BillingKind, PlatformDoc } from "@/api/client"
import { cn } from "@/lib/utils"
import { accountPlatform, platformColor, platformDoc, platformLabel, presetLabel, useClients, useTypes } from "@/lib/vendor"

const svgURL = (svg: string) => `data:image/svg+xml;charset=utf-8,${encodeURIComponent(svg)}`

/**
 * 平台的图标：SVG 用 <img> 画（上传的插件带的图标也不会跑脚本）。有深色图标时照 CPA 的 darkSrc 做法：
 * 浅色主题画 icon，深色主题画 icon_dark。没有图标时画显示名的第一个字，底色是平台的颜色。
 * 平台没读到时画一个同样大小的空位：一列标签里图标都占同样的宽度，文字左对齐。
 */
export function PlatformIcon({ platform, className }: { platform: PlatformDoc | undefined; className?: string }) {
  const box = cn("inline-block size-4 shrink-0", className)
  if (!platform) return <span aria-hidden className={box} />
  if (!platform.icon) {
    return (
      <span aria-hidden className={cn(box, "grid place-items-center rounded-sm text-[0.6rem] leading-none font-semibold text-white")}
        style={{ backgroundColor: platform.color }}>{[...platform.title][0] ?? "?"}</span>
    )
  }
  return (
    <>
      <img alt="" aria-hidden src={svgURL(platform.icon)} className={cn(box, "object-contain", platform.icon_dark && "dark:hidden")} data-platform={platform.name} />
      {platform.icon_dark ? <img alt="" aria-hidden src={svgURL(platform.icon_dark)} className={cn(box, "hidden object-contain dark:inline-block")} /> : null}
    </>
  )
}

/** 号名带它的平台图标（统计按账号分时用；号删了没有图标，留同样的空位）。 */
export function AccountName({ account, className }: { account: string; className?: string }) {
  useTypes()
  return (
    <span className={cn("inline-flex min-w-0 items-center gap-1.5", className)}>
      <PlatformIcon platform={platformDoc(accountPlatform(account))} />
      <span className="truncate">{account}</span>
    </span>
  )
}

/**
 * 平台的标签：平台图标加平台名（用户 11-27 定：插件只在插件页出现，别处显示平台）。
 * 例子：<PlatformTag platform="deepseek" /> 显示 DeepSeek 的图标和“DeepSeek”。空串（没尝试的请求）显示“-”。
 */
export function PlatformTag({ platform, className }: { platform: string | undefined; className?: string }) {
  useTypes()
  return (
    <Badge variant="secondary" className={cn("h-6 gap-1.5 px-2.5 text-foreground/80", className)} data-platform-tag={platform || undefined}>
      <PlatformIcon platform={platformDoc(platform)} className="size-3.5" />
      {platformLabel(platform)}
    </Badge>
  )
}

/**
 * 客户端的标签（客户端目录，和平台标签对称）：图标加显示名。例子：<HarnessTag harness="claude_code" /> 显示 Claude Code。
 * 空串（认不出的请求）显示“-”。
 */
export function HarnessTag({ harness, className }: { harness: string | undefined; className?: string }) {
  const clients = useClients()
  if (!harness) return <span className="text-muted-foreground">-</span>
  const h = clients.find((c) => c.name === harness)
  return (
    <Badge variant="secondary" className={cn("h-6 gap-1.5 px-2.5 text-foreground/80", className)} data-harness-tag={harness}>
      <PlatformIcon platform={h} className="size-3.5" />
      {h?.title || harness}
    </Badge>
  )
}

/**
 * 认证方式的标签：图标加“OAuth”或“API Key”，样子同平台标签（PlatformTag）；照 sub2api 账号列表的类型标签（图标加文字）。
 */
export function AuthTag({ auth, className }: { auth?: AuthKind; className?: string }) {
  if (!auth) return null
  const Icon = auth === "oauth" ? ShieldCheckIcon : KeyRoundIcon
  return (
    <Badge variant="secondary" className={cn("h-6 gap-1.5 px-2.5 text-foreground/80", className)} data-auth-tag={auth}>
      <Icon className="size-3.5" aria-hidden />
      {auth === "oauth" ? "OAuth" : "API Key"}
    </Badge>
  )
}

/** 小圆点，只用在账号页顶上的标签栏：平台的颜色。 */
export function VendorDot({ platform }: { platform?: string }) {
  useTypes()
  return <span className="inline-block size-2 shrink-0 rounded-full" style={{ backgroundColor: platformColor(platform) }} />
}


/** 计费方式的标签：订阅套餐 / 按量计费（和认证方式分开，不能从 auth 推）。 */
export function BillingTag({ billing, className }: { billing?: BillingKind; className?: string }) {
  if (!billing) return null
  return (
    <Badge variant="secondary" className={cn("h-6 px-2.5 text-foreground/80", className)} data-billing-tag={billing}>
      {billing === "subscription" ? "订阅套餐" : "按量计费"}
    </Badge>
  )
}

/** 产品预设的标签：平台下有预设时显示它的显示名。 */
export function PresetTag({ platform, preset }: { platform: string; preset?: string }) {
  if (!preset) return null
  return (
    <Badge variant="outline" className="h-6 px-2.5 text-xs text-muted-foreground" data-preset-tag={preset}>
      {presetLabel(platform, preset)}
    </Badge>
  )
}
