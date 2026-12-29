import type * as React from "react"
import { Columns3Icon, LayoutGridIcon, ListIcon } from "lucide-react"

import { Segmented } from "@/components/segmented"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu, DropdownMenuCheckboxItem, DropdownMenuContent, DropdownMenuGroup, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import { Skeleton } from "@/components/ui/skeleton"

/**
 * 列表页共用的部件（账号页、接入设置页、API 密钥页、用户页、请求记录页）：
 * 工具条（左边搜索、筛选，右边列设置、卡片 / 列表切换）、卡片网格、列设置菜单、卡片 / 列表切换。
 * 列表本身用 DataTable（components/data-table.tsx）。
 */

/** 布局：卡片或列表。 */
export type Layout = "cards" | "list"

/** 卡片 / 列表切换（shadcn ToggleGroup）。选择由页面记在浏览器里（useStored）。 */
export function LayoutToggle({ value, onChange }: { value: Layout; onChange: (v: Layout) => void }) {
  return (
    <Segmented label="布局" value={value} onChange={onChange}
      options={[{ value: "cards", label: <><LayoutGridIcon />卡片</> }, { value: "list", label: <><ListIcon />列表</> }]} />
  )
}

/** 一排工具：children 在左（搜索、筛选），end 靠右（列设置、布局切换）。窄屏时换行。 */
export function Toolbar({ children, end }: { children?: React.ReactNode; end?: React.ReactNode }) {
  return (
    <div className="flex flex-wrap items-center gap-2" data-slot="toolbar">
      {children}
      {end ? <div className="ml-auto flex flex-wrap items-center gap-2">{end}</div> : null}
    </div>
  )
}

/** 卡片网格：每张至少 340 像素宽，自动排几列。loading 时画 3 张占位。 */
export function CardGrid({ loading = false, children }: { loading?: boolean; children?: React.ReactNode }) {
  return (
    <div className="grid grid-cols-[repeat(auto-fill,minmax(min(100%,340px),1fr))] gap-4" data-slot="card-grid">
      {loading ? [0, 1, 2].map((i) => <Skeleton key={i} className="h-64 rounded-xl" />) : children}
    </div>
  )
}

/** 列设置：勾掉的列藏起来。columns 是能藏的列（编号、名字）。 */
export function ColumnsMenu({ columns, hidden, onChange }: {
  columns: readonly { id: string; label: string }[]
  hidden: readonly string[]
  onChange: (hidden: string[]) => void
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="outline" />}><Columns3Icon data-icon="inline-start" />列设置</DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-40">
        <DropdownMenuGroup>
          {columns.map((c) => (
            <DropdownMenuCheckboxItem key={c.id} checked={!hidden.includes(c.id)}
              onCheckedChange={(on) => onChange(on ? hidden.filter((x) => x !== c.id) : [...hidden, c.id])}>{c.label}</DropdownMenuCheckboxItem>
          ))}
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
