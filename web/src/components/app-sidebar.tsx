import * as React from "react"
import { EllipsisVerticalIcon, LockKeyholeIcon, LogOutIcon, WaypointsIcon } from "lucide-react"
import { toast } from "sonner"

import { PasswordDialog } from "@/components/password-dialog"
import { VersionBadge } from "@/components/version-badge"
import { Avatar, AvatarFallback } from "@/components/ui/avatar"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuBadge,
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from "@/components/ui/sidebar"
import { api } from "@/api/client"
import { href } from "@/lib/router"
import type { NavGroup } from "@/lib/routes"
import { useSession } from "@/lib/session"

/** 侧边栏上某一页右边的小字：例如账号页写号数，有异常的号时加红点。 */
export type NavBadges = Record<string, { count?: number; alert?: boolean }>

/**
 * 侧边栏（shadcn sidebar-07 的样子）：顶上产品名和版本号（VersionBadge，点开看更新）；按组列页面（管理员：运行、网关、观测、控制；普通用户：我的）；
 * 左下角是当前用户，菜单里有改密码、登出。内容区顶上的按钮收起成只剩图标。
 */
export function AppSidebar({ nav, active, badges, onSignOut, ...props }: React.ComponentProps<typeof Sidebar> & {
  nav: NavGroup[]
  active: string
  badges?: NavBadges
  onSignOut: () => void
}) {
  const { isMobile, setOpenMobile } = useSidebar()
  const { name, admin, expire } = useSession()
  const [changing, setChanging] = React.useState(false)
  const [round, setRound] = React.useState(0)
  const changePassword = async (password: string, old: string) => {
    await api.changeMyPassword({ old_password: old, password })
    toast.success("密码已修改，请重新登录")
    expire("密码已修改，请重新登录")
  }
  return (
    <Sidebar collapsible="icon" {...props}>
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton size="lg" render={<a href={href(`/${nav[0].pages[0].id}`)} />}>
              <span className="flex size-8 shrink-0 items-center justify-center rounded-lg bg-sidebar-primary text-sidebar-primary-foreground"><WaypointsIcon className="size-4" /></span>
              <span className="grid flex-1 leading-tight">
                <span className="truncate font-semibold">Rosetta</span>
                <VersionBadge admin={admin} />
              </span>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        {nav.map((g) => (
          <SidebarGroup key={g.label}>
            <SidebarGroupLabel>{g.label}</SidebarGroupLabel>
            <SidebarGroupContent>
              <SidebarMenu>
                {g.pages.map((p) => {
                  const b = badges?.[p.id]
                  return (
                    <SidebarMenuItem key={p.id}>
                      <SidebarMenuButton tooltip={p.title} isActive={p.id === active}
                        render={<a href={href(`/${p.id}`)} onClick={() => setOpenMobile(false)} />}>
                        <p.icon />
                        <span>{p.title}</span>
                      </SidebarMenuButton>
                      {b?.count !== undefined ? (
                        <SidebarMenuBadge className="gap-1 tabular-nums">
                          {b.alert ? <span className="size-1.5 rounded-full bg-destructive" aria-label="异常" /> : null}
                          {b.count}
                        </SidebarMenuBadge>
                      ) : null}
                    </SidebarMenuItem>
                  )
                })}
              </SidebarMenu>
            </SidebarGroupContent>
          </SidebarGroup>
        ))}
      </SidebarContent>
      <SidebarFooter>
        <SidebarMenu>
          <SidebarMenuItem>
            <DropdownMenu>
              <DropdownMenuTrigger render={<SidebarMenuButton size="lg" className="aria-expanded:bg-muted" />}>
                <Avatar className="size-8 rounded-lg"><AvatarFallback className="rounded-lg">{(name[0] ?? "?").toUpperCase()}</AvatarFallback></Avatar>
                <div className="grid flex-1 text-left text-sm leading-tight">
                  <span className="truncate font-medium">{name}</span>
                  <span className="truncate text-xs text-muted-foreground">{admin ? "管理员" : "用户"}</span>
                </div>
                <EllipsisVerticalIcon className="ml-auto" />
              </DropdownMenuTrigger>
              <DropdownMenuContent className="min-w-48" side={isMobile ? "bottom" : "right"} align="end" sideOffset={4}>
                <DropdownMenuGroup>
                  <DropdownMenuLabel className="text-xs text-muted-foreground">已登录：{name}</DropdownMenuLabel>
                </DropdownMenuGroup>
                <DropdownMenuSeparator />
                <DropdownMenuItem onClick={() => { setRound((n) => n + 1); setChanging(true) }}><LockKeyholeIcon />修改密码</DropdownMenuItem>
                <DropdownMenuItem onClick={onSignOut}><LogOutIcon />退出登录</DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarFooter>
      <PasswordDialog key={round} open={changing} onOpenChange={setChanging} name={name} self onSubmit={changePassword} />
    </Sidebar>
  )
}
