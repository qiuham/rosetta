import * as React from "react"
import { CheckIcon, CopyIcon } from "lucide-react"

import { HarnessTag, PlatformTag } from "@/components/plugin-tag"
import { Ms, OutcomeBadge } from "@/components/requests/cells"
import { LoadError } from "@/components/states"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { api, type RequestRow } from "@/api/client"
import { useLoad } from "@/hooks/use-load"
import { formatRate, formatTPS, formatTime, transportText } from "@/lib/format"

function Copy({ text }: { text: string }) {
  const [done, setDone] = React.useState(false)
  return (
    <Button variant="ghost" size="icon-xs" aria-label="复制" onClick={() => {
      void navigator.clipboard.writeText(text).then(() => setDone(true)).catch(() => undefined)
    }}>{done ? <CheckIcon /> : <CopyIcon />}</Button>
  )
}

/** token 数写全（例 90,000）；拿不到用量时写 —。 */
function Num({ n }: { n: number | undefined }) {
  return <span className="tabular-nums">{n === undefined ? "—" : n.toLocaleString("en-US")}</span>
}

/** 一格：小字标签，下面是值。 */
function Item({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex min-w-0 flex-col gap-0.5">
      <dt className="text-xs text-muted-foreground">{label}</dt>
      <dd className="min-w-0 break-words">{children}</dd>
    </div>
  )
}

/**
 * 一个请求的详情（点请求记录的一行弹出）：记录里的全部字段。
 * 后端只存这些：不存对话内容、令牌，也不存上游错误正文、每次尝试。没正常完成的请求多记失败原因和上游回的消息种类（11-29）。token 数拿不到用量时写“没有用量”。
 */
function Detail({ row, admin }: { row: RequestRow; admin: boolean }) {
  const load = React.useCallback(() => api.request(row.seq), [row.seq])
  const { data, error, reload } = useLoad(load)
  const r = data ?? row
  return (
    <>
      <DialogHeader>
        <DialogTitle className="flex items-center gap-2">请求详情 <OutcomeBadge row={r} /></DialogTitle>
        <DialogDescription className="flex items-center gap-1 font-mono text-xs">
          <span className="truncate">{r.request_id}</span><Copy text={r.request_id} />
        </DialogDescription>
      </DialogHeader>
      <div className="flex min-h-0 flex-col gap-5 overflow-y-auto">
        <dl className="grid grid-cols-2 gap-x-4 gap-y-3 sm:grid-cols-4">
          <Item label="时间"><span className="tabular-nums">{formatTime(r.at)}</span></Item>
          <Item label="用户">{r.user || "—"}</Item>
          <Item label="API 密钥">{r.test ? "测试" : r.key}</Item>
          <Item label="模型"><span className="font-mono text-xs">{r.model || "—"}</span></Item>
          <Item label="客户端"><HarnessTag harness={r.harness} /></Item>
          {admin ? <Item label="平台">{r.platform ? <PlatformTag platform={r.platform} /> : "—"}</Item> : null}
          {admin ? <Item label="账号">{r.account || "—"}</Item> : null}
          <Item label="耗时"><Ms ms={r.duration_ms} /></Item>
          <Item label="首字耗时">{r.first_token_ms != null ? <Ms ms={r.first_token_ms} /> : "—"}</Item>
          <Item label="生成速度（估算）"><span className="tabular-nums" title="首字后估算，含推理 token">{formatTPS(r.decode_tps)}</span></Item>
          <Item label="整体速度"><span className="tabular-nums" title="输出 token ÷ 总耗时（含首字等待）">{formatTPS(r.tps)}</span></Item>
          <Item label="尝试次数">{r.attempts}</Item>
          <Item label="方式">{r.transport ? transportText[r.transport] ?? r.transport : "—"}</Item>
          {admin ? <Item label="上游方式">{r.upstream_transport ? transportText[r.upstream_transport] ?? r.upstream_transport : "—"}</Item> : null}
          <Item label="输入"><Num n={r.tokens?.input} /></Item>
          <Item label="缓存读取"><Num n={r.tokens?.cache_read} /></Item>
          <Item label="缓存创建"><Num n={r.tokens?.cache_write} /></Item>
          <Item label="输出"><Num n={r.tokens?.output} /></Item>
          <Item label="缓存命中率"><span className="tabular-nums">{r.tokens ? formatRate(r.tokens.hit_rate, 1) : "无用量"}</span></Item>
        </dl>
        {admin && (r.fail || r.events) ? (
          <dl className="grid gap-3" data-slot="failure">
            <Item label="失败原因"><span className="font-mono text-xs">{r.fail || "—"}</span></Item>
            <Item label="上游回的消息（最后一次尝试，只记种类）">
              {r.events ? <span className="font-mono text-xs break-all">{r.events}</span> : <span className="text-muted-foreground">没收到消息</span>}
            </Item>
          </dl>
        ) : null}
        {error ? <LoadError message={error} onRetry={reload} /> : null}
      </div>
    </>
  )
}

export function RequestDetailDialog({ row, admin, onOpenChange }: { row: RequestRow | null; admin: boolean; onOpenChange: (open: boolean) => void }) {
  return (
    <Dialog open={row !== null} onOpenChange={onOpenChange}>
      <DialogContent className="flex max-h-[min(90svh,48rem)] flex-col sm:max-w-3xl">
        {row ? <Detail key={row.seq} row={row} admin={admin} /> : null}
      </DialogContent>
    </Dialog>
  )
}
