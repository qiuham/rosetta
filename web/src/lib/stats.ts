/** 仪表盘和用量页共用：时间范围的选项。 */
import type { Range } from "@/api/client"

export const ranges = [
  { value: "today", label: "今天" },
  { value: "7d", label: "7 天" },
  { value: "30d", label: "30 天" },
] as const satisfies readonly { value: Range; label: string }[]
