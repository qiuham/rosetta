import { EllipsisIcon, GaugeIcon, RotateCcwIcon, KeyRoundIcon, LogInIcon, PlugZapIcon, RefreshCwIcon, SettingsIcon, SnowflakeIcon, Trash2Icon } from "lucide-react"

import { AccountState } from "@/components/account-state"
import { canProbe, inferenceIsOAuth, modelsLine, overrideNames } from "@/components/accounts/model"
import { SubscriptionLine } from "@/components/accounts/subscription"
import { PlanTag } from "@/components/accounts/plan"
import { TokenLine } from "@/components/accounts/token-line"
import { useTodayTokens } from "@/components/accounts/today-tokens"
import { ErrorLine } from "@/components/error-line"
import { AuthTag, BillingTag, PlatformTag, PresetTag } from "@/components/platform-tag"
import { CardsStat, QuotaBlock } from "@/components/accounts/quota"
import { AccountHealth } from "@/components/accounts/health"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardFooter, CardHeader, CardTitle } from "@/components/ui/card"
import { Checkbox } from "@/components/ui/checkbox"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { Label } from "@/components/ui/label"
import { Switch } from "@/components/ui/switch"
import type { Account } from "@/api/client"
import { formatCount, formatRate } from "@/lib/format"
import { cn } from "@/lib/utils"

/**
 * 今天的一个统计数：灰字名称 + 数值，整项不断行（照 CPA AuthFileCard 的 metaRow：metaMetricLabel 小灰字 + 数值）。
 * 例：今日 Token 12.3 万；缓存命中 85.2%。
 */
function Stat({ label, value, title }: { label: string; value: string; title?: string }) {
  return (
    <span className="inline-flex items-center gap-1.5 leading-4 whitespace-nowrap" title={title} data-slot="stat">
      <span className="text-muted-foreground">{label}</span>
      <span className="font-medium tabular-nums">{value}</span>
    </span>
  )
}

/** 一个小标签：优先级、并发、代理这些。 */
function Chip({ children, title, tone }: { children: React.ReactNode; title?: string; tone?: "accent" }) {
  return <Badge title={title} variant={tone ? "outline" : "secondary"} className={cn(tone && "border-primary/40 text-primary")}>{children}</Badge>
}

/**
 * “更多”菜单：卡片和列表共用。菜单项带文字，只列这个号能做的；“删除”放最后、红色（点了先确认）。
 * 例：登录的号有“重新授权”“刷新令牌”；在冷却的号有“清除冷却”；有重置卡的号有“使用重置卡”。
 */
export function AccountMenu({ account: a, act }: { account: Account; act: CardActions }) {
  const oauth = inferenceIsOAuth(a)
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="outline" size="sm" aria-label={`${a.id} 的更多操作`} />}>
        <EllipsisIcon data-icon="inline-start" />更多
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-36">
        <DropdownMenuItem onClick={() => act.test(a)}><PlugZapIcon />测试连接</DropdownMenuItem>
        {canProbe(a) ? <DropdownMenuItem onClick={() => act.probe(a)}><GaugeIcon />{a.usage_capability === "balance" ? "查询余额" : "查询额度"}</DropdownMenuItem> : null}
        {a.credits.cards > 0 ? <DropdownMenuItem onClick={() => act.useCard(a)}><RotateCcwIcon />使用重置卡</DropdownMenuItem> : null}
        <DropdownMenuItem onClick={() => act.sync(a)}><RefreshCwIcon />同步模型</DropdownMenuItem>
        {oauth ? <DropdownMenuItem onClick={() => act.refresh(a)}><KeyRoundIcon />刷新令牌</DropdownMenuItem> : null}
        {oauth ? <DropdownMenuItem onClick={() => act.relogin(a)}><LogInIcon />重新授权</DropdownMenuItem> : null}
        {a.enabled && a.cooldown ? <DropdownMenuItem onClick={() => act.toggle(a, true)}><SnowflakeIcon />清除冷却</DropdownMenuItem> : null}
        <DropdownMenuSeparator />
        <DropdownMenuItem variant="destructive" onClick={() => act.remove(a)}><Trash2Icon />删除</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export type CardActions = {
  /** 平台选项的中文名（选项名 → Schema 的 title），例 {models: "接的模型"}。 */
  titles: Record<string, string>
  select: (id: string, on: boolean) => void
  models: (a: Account) => void
  relogin: (a: Account) => void
  settings: (a: Account) => void
  remove: (a: Account) => void
  /** on 为真是手动启用：一起撤掉冷却、清掉停用原因（同 rosetta account set --enabled true）；为假是暂停。 */
  toggle: (a: Account, on: boolean) => void
  probe: (a: Account) => void
  /** 使用重置卡（POST /accounts/{id}/use-card）：先确认。只在号有卡时出现。 */
  useCard: (a: Account) => void
  /** 重新拉这个号的模型清单（POST /accounts/{id}/sync）。 */
  sync: (a: Account) => void
  /** 测试连接（POST /accounts/{id}/test）：打开测试对话框。 */
  test: (a: Account) => void
  /** 马上刷新令牌（POST /accounts/{id}/refresh）。 */
  refresh: (a: Account) => void
}


/**
 * 一个号的卡片（设计稿第二节），从上到下：名字、平台标签（平台图标 + 平台名）、状态（正常 / 限流 · 52m 后恢复 / 错误 / 暂停，
 * AccountState）和备注 → 额度（每个窗口一行）→ 今天的 token、缓存命中、重置卡（“图标 4 · 3d14h”，有卡才写）→ 最近 24 小时的请求（成功、失败、状态条，health.tsx）→ 属性标签（优先级、并发、代理、改了几项设置）
 * → 模型清单一句话（同步失败时是一句短话，原文点“详情”看）、订阅到期（知道时）、令牌一行（TokenLine：多久后过期、几点刷过，或刷新失败的原因）。
 * 底部只有“编辑”、“更多”菜单（测试连接、查询额度、同步模型、刷新令牌、重新授权、清除冷却、删除）和调度开关（关掉是暂停）。
 */
export function AccountCard({ account: a, selected, act }: { account: Account; selected: boolean; act: CardActions }) {
  const oauth = inferenceIsOAuth(a)
  const today = useTodayTokens(a.id)
  const ml = modelsLine(a)
  const changed = a.overrides.map((o) => overrideNames[o] ?? act.titles[o] ?? o)
  return (
    <Card className={cn("min-w-0", selected && "ring-2 ring-primary", !a.enabled && "opacity-70")} data-account={a.id}>
      <CardHeader className="gap-1">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <Checkbox checked={selected} onCheckedChange={(v) => act.select(a.id, v === true)} aria-label={`选择 ${a.id}`} />
          <CardTitle className="min-w-0 truncate font-semibold">{a.id}</CardTitle>
          <PlatformTag platform={a.platform} />
          <PresetTag platform={a.platform} preset={a.preset} />
          <PlanTag account={a} />
        </div>
        <CardDescription className="flex min-w-0 items-center gap-2 text-xs">
          <AccountState account={a} />
          <span className="truncate">{[a.note, a.email || a.key_hint].filter(Boolean).join(" · ")}</span>
        </CardDescription>
      </CardHeader>

      <CardContent className="flex flex-1 flex-col gap-3">
        <QuotaBlock account={a} />

        {/* 统计行：每一项都是“标签或图标 + 数字”，竖直居中、项内间距和项间距各一样（v5-deepseek：重置卡的图标以前按基线排，低了 3 像素）。 */}
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-xs leading-4" data-slot="today-stats">
          <Stat label="今日 Token" value={formatCount(today?.total ?? 0)}
            title={today ? `输入 ${today.input}，缓存读取 ${today.cache_read}，缓存创建 ${today.cache_write}，输出 ${today.output}` : undefined} />
          <Stat label="缓存命中" value={today && today.total > 0 ? formatRate(today.hit_rate, 1) : "—"} />
          <CardsStat account={a} />
        </div>

        <AccountHealth id={a.id} />

        <div className="flex flex-wrap gap-1.5" data-slot="props">
          <Chip>并发 {a.max_concurrency || "不限制"}</Chip>
          <Chip>{a.proxy ? "代理" : "无代理"}</Chip>
          <AuthTag auth={a.auth} className="h-5 px-2" />
          <BillingTag billing={a.billing} className="h-5 px-2" />
          {changed.length ? <Chip tone="accent" title={changed.join("、")}>自定义 {changed.length} 项</Chip> : null}
        </div>

        <div className="mt-auto flex flex-col gap-1">
          {a.models_error ? <ErrorLine what="同步失败" raw={a.models_error} className="text-destructive" /> : (
            <p className={cn("text-xs", ml.bad ? "text-destructive" : "text-muted-foreground")} data-slot="models-line">
              <Button type="button" variant="link" size="xs" className="h-auto p-0 text-xs font-normal text-current" onClick={() => act.models(a)}>{ml.text}</Button>
            </p>
          )}
          <SubscriptionLine until={a.subscription_until} />
          {oauth ? <TokenLine account={a} /> : null}
        </div>
      </CardContent>

      <CardFooter className="gap-1.5">
        <Button variant="outline" size="sm" onClick={() => act.settings(a)}><SettingsIcon data-icon="inline-start" />编辑</Button>
        <AccountMenu account={a} act={act} />
        <Label className="ml-auto shrink-0 text-xs font-normal whitespace-nowrap text-muted-foreground">
          调度
          <Switch checked={a.enabled} onCheckedChange={(v) => act.toggle(a, v)} aria-label={`调度 ${a.id}`} />
        </Label>
      </CardFooter>
    </Card>
  )
}
