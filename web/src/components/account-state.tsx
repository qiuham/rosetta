import { ToneBadge } from "@/components/tone-badge"
import type { Account } from "@/api/client"
import { credentialText, formatLeft, formatShort, reasonText } from "@/lib/format"

/**
 * 一个号现在能不能用，一个徽章说清：停用 > 凭据有问题 > 冷却中 > 正常。
 * 例子：冷却中的号写“冷却中 · 52m 后恢复 · 额度用完”（悬停看恢复时刻）；上游封了的号写“停用：disable: TOS_VIOLATION”。
 */
export function AccountState({ account }: { account: Account }) {
  if (!account.enabled) return <ToneBadge tone="dim">已停用{account.disabled_reason ? `：${account.disabled_reason}` : ""}</ToneBadge>
  if (account.credential_state !== "ok") return <ToneBadge tone="red">{credentialText(account.credential_state)}</ToneBadge>
  if (account.cooldown) {
    const left = formatLeft(account.cooldown.until)
    return (
      <ToneBadge tone="yellow" title={`${formatShort(account.cooldown.until)} 恢复`}>
        冷却中{left ? ` · ${left} 后恢复` : ""} · {reasonText(account.cooldown.reason)}
      </ToneBadge>
    )
  }
  return <ToneBadge tone="green">正常</ToneBadge>
}
