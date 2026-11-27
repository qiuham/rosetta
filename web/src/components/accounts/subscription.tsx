import { subscriptionText } from "@/components/accounts/model"
import { formatShort } from "@/lib/format"
import { cn } from "@/lib/utils"

/** 卡片上订阅到期的一行：“订阅 12-15 到期”“订阅 2d13h 后到期”（黄）“订阅已过期”（红）。不知道时不显示。悬停看到期时刻。 */
export function SubscriptionLine({ until }: { until: string | null }) {
  if (!until) return null
  const s = subscriptionText(until)
  return <p data-slot="subscription" className={cn("text-xs", s.tone || "text-muted-foreground")} title={`${formatShort(until)} 到期`}>{s.line}</p>
}
