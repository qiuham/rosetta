import { createColumnHelper, tableFeatures, type ColumnDef, type RowData } from "@tanstack/react-table"

/**
 * shadcn Data Table（TanStack Table v9）用的列定义。数据由接口给，表只负责显示：
 * 不在前端排序、筛选、分页，所以只用核心的行模型，不注册别的功能。
 */
type ColumnMeta = {
  /** 表头和单元格都加的 class，例如对齐、宽度。 */
  className?: string
}

export const tableFeaturesCore = tableFeatures({ columnMeta: {} as ColumnMeta })
type Features = typeof tableFeaturesCore

// oxlint-disable-next-line typescript/no-explicit-any -- TanStack 的列定义要 any 才能放进同一个数组
export type Columns<T extends RowData> = ColumnDef<Features, T, any>[]

export function columnHelper<T extends RowData>() {
  return createColumnHelper<Features, T>()
}
