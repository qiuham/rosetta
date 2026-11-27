import { MoonIcon, RefreshCwIcon, SunIcon } from "lucide-react"
import { useTheme } from "next-themes"

import { Button } from "@/components/ui/button"
import { Separator } from "@/components/ui/separator"
import { SidebarTrigger } from "@/components/ui/sidebar"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"

/** 一个图标按钮，悬停有说明。 */
function IconButton({ label, onClick, children }: { label: string; onClick: () => void; children: React.ReactNode }) {
  return (
    <Tooltip>
      <TooltipTrigger render={<Button variant="ghost" size="icon-sm" aria-label={label} onClick={onClick} />}>{children}</TooltipTrigger>
      <TooltipContent side="bottom">{label}</TooltipContent>
    </Tooltip>
  )
}

/** 内容区顶上的一条（照 shadcn dashboard-01 的 site-header）：收起侧边栏、当前页名；右边刷新、深浅色。 */
export function SiteHeader({ title, onRefresh }: { title: string; onRefresh: () => void }) {
  const { resolvedTheme, setTheme } = useTheme()
  const dark = resolvedTheme === "dark"
  return (
    <header className="sticky top-0 z-30 flex h-12 shrink-0 items-center gap-2 border-b bg-background px-4 lg:px-6">
      <SidebarTrigger className="-ml-1" />
      <Separator orientation="vertical" className="mx-2 data-vertical:h-4 data-vertical:self-center" />
      <span className="text-sm font-medium">{title}</span>
      <div className="ml-auto flex items-center gap-1">
        <IconButton label="刷新" onClick={onRefresh}><RefreshCwIcon /></IconButton>
        <IconButton label={dark ? "浅色模式" : "深色模式"} onClick={() => setTheme(dark ? "light" : "dark")}>{dark ? <SunIcon /> : <MoonIcon />}</IconButton>
      </div>
    </header>
  )
}
