import {
  ActivityIcon,
  ChartColumnIcon,
  KeyRoundIcon,
  LayoutDashboardIcon,
  Settings2Icon,
  RouteIcon,
  ServerIcon,
  UsersIcon,
  type LucideIcon,
} from "lucide-react"

/** 一页。地址是 /<id>，例如 /accounts。 */
export type Page = { id: string; title: string; icon: LucideIcon }

/** 侧边栏的一组。 */
export type NavGroup = { label: string; pages: Page[] }

/** 管理员的导航：运行、网关、观测、控制四组（照 CPA）。 */
export const adminNav: NavGroup[] = [
  { label: "运行", pages: [{ id: "dashboard", title: "仪表盘", icon: LayoutDashboardIcon }] },
  {
    label: "网关",
    pages: [
      { id: "accounts", title: "账号", icon: ServerIcon },
      { id: "routing", title: "路由", icon: RouteIcon },
      { id: "settings", title: "接入设置", icon: Settings2Icon },
    ],
  },
  { label: "观测", pages: [{ id: "requests", title: "请求记录", icon: ActivityIcon }] },
  {
    label: "控制",
    pages: [
      { id: "users", title: "用户", icon: UsersIcon },
      { id: "keys", title: "API 密钥", icon: KeyRoundIcon },
    ],
  },
]

/** 普通用户的导航：只有自己的用量、key、请求。 */
export const userNav: NavGroup[] = [
  {
    label: "我的",
    pages: [
      { id: "usage", title: "用量", icon: ChartColumnIcon },
      { id: "keys", title: "API 密钥", icon: KeyRoundIcon },
      { id: "requests", title: "请求记录", icon: ActivityIcon },
    ],
  },
]

/** 这个身份能看的全部页。 */
export function pagesOf(nav: NavGroup[]): Page[] {
  return nav.flatMap((g) => g.pages)
}

/** 路径的第一段，例如 /keys/abc → keys。 */
export function pageId(path: string) {
  return path.replace(/^\/+/, "").split("/")[0]
}

/**
 * 从路径找当前页。找不到（地址写错，或这个身份看不了，例如普通用户输了 /accounts）返回 null，
 * 由外壳跳回第一页。
 */
export function pageOf(path: string, nav: NavGroup[]): Page | null {
  const id = pageId(path)
  const all = pagesOf(nav)
  return all.find((p) => p.id === id) ?? null
}

/** 这个身份的首页地址。 */
export function homeOf(nav: NavGroup[]) {
  return `/${pagesOf(nav)[0].id}`
}
