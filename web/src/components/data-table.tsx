import type * as React from "react"
import { useTable, type RowData } from "@tanstack/react-table"

import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"
import { tableFeaturesCore as features, type Columns } from "@/lib/table"

/**
 * 数据表（shadcn Table，照 shadcn 的 Data Table 例子：圆角外框、表头浅底）。列用 lib/table 的 columnHelper 定义；
 * 排序、筛选、翻页由接口或页面做。第一列、最后一列多留一点边，内容不贴着圆角外框。
 * 账号页、接入设置页、API 密钥页、用户页、请求记录页都用它。
 */
export function DataTable<T extends RowData>({
  columns,
  data,
  rowId,
  loading = false,
  empty,
  onRowClick,
  rowProps,
}: {
  columns: Columns<T>
  data: T[]
  rowId: (row: T) => string
  /** 第一次加载、还没有数据时显示几行占位。 */
  loading?: boolean
  /** 没有数据时整行显示的内容。 */
  empty: React.ReactNode
  /** 点一行时调（例如弹窗看详情）。给了它，行可点、悬停变色。 */
  onRowClick?: (row: T) => void
  /** 每行加的属性，例如 data-platform、选中时 data-state="selected"。 */
  rowProps?: (row: T) => Record<string, string | undefined>
}) {
  const table = useTable({ features, columns, data, getRowId: rowId })
  const count = table.getAllLeafColumns().length
  return (
    <TableFrame>
      <Table>
        <TableHeader className="bg-muted/50">
          {table.getHeaderGroups().map((group) => (
            <TableRow key={group.id}>
              {group.headers.map((header) => (
                <TableHead key={header.id} className={header.column.columnDef.meta?.className}>
                  {header.isPlaceholder ? null : <table.FlexRender header={header} />}
                </TableHead>
              ))}
            </TableRow>
          ))}
        </TableHeader>
        <TableBody aria-busy={loading}>
          {table.getRowModel().rows.map((row) => (
            <TableRow key={row.id} className={onRowClick ? "cursor-pointer" : undefined} {...rowProps?.(row.original)}
              onClick={onRowClick ? () => onRowClick(row.original) : undefined}>
              {row.getAllCells().map((cell) => (
                <TableCell key={cell.id} className={cell.column.columnDef.meta?.className}>
                  <table.FlexRender cell={cell} />
                </TableCell>
              ))}
            </TableRow>
          ))}
          {loading && data.length === 0
            ? [0, 1, 2].map((i) => (
              <TableRow key={`skeleton-${i}`}>
                <TableCell colSpan={count}><Skeleton className="h-5 w-full" /></TableCell>
              </TableRow>
            ))
            : null}
          {!loading && data.length === 0 ? (
            <TableRow>
              <TableCell colSpan={count} className="h-24 text-center whitespace-normal text-muted-foreground">{empty}</TableCell>
            </TableRow>
          ) : null}
        </TableBody>
      </Table>
    </TableFrame>
  )
}

/** 表格的外框：圆角边框；第一列、最后一列多留一点边，内容不贴着外框。DataTable 和别处直接用 shadcn Table 的表都套它。 */
export function TableFrame({ children, className, ...props }: React.ComponentProps<"div">) {
  return (
    <div className={cn("overflow-hidden rounded-lg border [&_tr>*:first-child]:pl-4 [&_tr>*:last-child]:pr-4", className)} data-slot="data-table" {...props}>
      {children}
    </div>
  )
}
