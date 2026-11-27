import type { Account } from "@/api/client"
import { allPlans } from "@/components/accounts/model"
import { Badge } from "@/components/ui/badge"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { formatShort } from "@/lib/format"

/**
 * 订阅套餐的小标签（v4-plans）：插件认出的显示名，例“Max 20x”“Pro 5x”“Ultra”。没认出过时不显示。
 * 样子同平台标签、认证方式标签。悬停显示是哪个时刻查到的。
 */
export function PlanTag({ account: a }: { account: Pick<Account, "plan" | "plan_at"> }) {
  if (!a.plan) return null
  return (
    <Badge variant="secondary" className="h-6 shrink-0 px-2.5 text-foreground/80" data-slot="plan"
      title={a.plan_at ? `${formatShort(a.plan_at)} 更新` : undefined}>
      {a.plan}
    </Badge>
  )
}

/** 套餐筛选（只在有号认出了套餐时出现）：全部，加上这些号里出现过的套餐（按名字排）。 */
export function PlanFilter({ accounts, value, onChange }: { accounts: Account[]; value: string; onChange: (v: string) => void }) {
  const names = [...new Set(accounts.map((a) => a.plan).filter(Boolean))].sort((x, y) => x.localeCompare(y, "en", { numeric: true }))
  if (!names.length) return null
  const items = [{ value: allPlans, label: "全部套餐" }, ...names.map((n) => ({ value: n, label: n }))]
  return (
    <Select value={names.includes(value) ? value : allPlans} onValueChange={(v) => onChange(String(v))} items={items}>
      <SelectTrigger className="w-32" aria-label="套餐"><SelectValue /></SelectTrigger>
      <SelectContent>{items.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}</SelectContent>
    </Select>
  )
}
