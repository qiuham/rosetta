import type * as React from "react"

import { Card, CardAction, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"

/** 顶上的数字格（照 shadcn dashboard-01 的 section-cards）：小字标题、大数字、右上角可放徽章。 */
export function StatCard({ label, value, badge, loading }: {
  label: string
  value: React.ReactNode
  badge?: React.ReactNode
  loading?: boolean
}) {
  return (
    <Card className="min-w-0">
      <CardHeader>
        <CardDescription>{label}</CardDescription>
        <CardTitle className="truncate text-2xl font-semibold tabular-nums">
          {loading ? <Skeleton className="h-8 w-24" /> : value}
        </CardTitle>
        {badge ? <CardAction>{badge}</CardAction> : null}
      </CardHeader>
    </Card>
  )
}
