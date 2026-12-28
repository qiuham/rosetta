import { ToneBadge } from "@/components/tone-badge"
import { statusOf } from "@/components/accounts/model"
import type { Account } from "@/api/client"
import { credentialText, formatLeft, formatShort, reasonText } from "@/lib/format"

/**
 * 号的状态，一个徽章（照 sub2api：正常、限流、错误、暂停，见 statusOf）。细节放在悬停提示里。
 * 例子：冷却中的号写“限流 · 52m 后恢复”，悬停看“额度用完 · 11-29 14:20 恢复”；上游封了的号写“错误”，悬停看“disable: TOS_VIOLATION”。
 */
export function AccountState({ account }: { account: Account }) {
  switch (statusOf(account)) {
    case "paused":
      return <ToneBadge tone="dim" title="不接请求；令牌刷新、查额度、同步模型照做">暂停</ToneBadge>
    case "error":
      return <ToneBadge tone="red" title={account.enabled ? credentialText(account.credential_state) : account.disabled_reason}>错误</ToneBadge>
    case "limited": {
      const cd = account.cooldown!
      const left = formatLeft(cd.until)
      return <ToneBadge tone="yellow" title={`${reasonText(cd.reason)}${cd.model ? `（${cd.model}）` : ""} · ${formatShort(cd.until)} 恢复`}>限流{left ? ` · ${left} 后恢复` : ""}</ToneBadge>
    }
    default: {
      const cd = account.cooldown
      const title = cd?.model ? `模型 ${cd.model} 冷却中：${reasonText(cd.reason)} · ${formatShort(cd.until)} 恢复` : undefined
      return <ToneBadge tone="green" title={title}>正常</ToneBadge>
    }
  }
}
