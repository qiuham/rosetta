import { Ms, OutcomeBadge, TokenCell } from "@/components/requests/cells"
import { HarnessTag, PlatformTag } from "@/components/plugin-tag"
import { ToneBadge } from "@/components/tone-badge"
import type { RequestRow } from "@/api/client"
import { formatTPS, formatTime, transportText } from "@/lib/format"
import { columnHelper, type Columns } from "@/lib/table"

const col = columnHelper<RequestRow>()

const dim = (s: React.ReactNode) => <span className="text-muted-foreground">{s}</span>

/** 能藏的列：id 和名字（“列”菜单里用）。 */
export const requestColumns = [
  { id: "at", label: "时间" },
  { id: "user", label: "用户", admin: true },
  { id: "key", label: "API 密钥" },
  { id: "harness", label: "客户端" },
  { id: "account", label: "账号", admin: true },
  { id: "model", label: "模型" },
  { id: "duration", label: "耗时" },
  { id: "first_token", label: "首字" },
  { id: "tps", label: "整体速度" },
  { id: "decode_tps", label: "生成速度" },
  { id: "tokens", label: "Token" },
  { id: "transport", label: "方式" },
  { id: "result", label: "结果" },
  { id: "attempts", label: "尝试次数", admin: true },
] as const

export function columns(): Columns<RequestRow> {
  return [
    col.accessor("at", { id: "at", header: "时间", meta: { className: "whitespace-nowrap tabular-nums" }, cell: ({ getValue }) => formatTime(getValue()).slice(5) }),
    col.accessor("user", { id: "user", header: "用户", cell: ({ getValue }) => getValue() || dim("—") }),
    col.accessor("key", { id: "key", header: "API 密钥", meta: { className: "max-w-36" },
      // 测试连接发的请求没有 key，标“测试”
      cell: ({ row, getValue }) => row.original.test ? <ToneBadge tone="cyan">测试</ToneBadge> : <span className="block truncate" title={getValue()}>{getValue()}</span> }),
    // 发请求的客户端（11-30 加，按 User-Agent 认；认不出写“-”）
    col.accessor("harness", { id: "harness", header: "客户端", meta: { className: "whitespace-nowrap" },
      cell: ({ getValue }) => <HarnessTag harness={getValue()} className="h-5 px-2" /> }),
    col.display({
      id: "account", header: "账号",
      cell: ({ row }) => row.original.account ? (
        <div className="flex min-w-0 items-center gap-1.5">
          <PlatformTag platform={row.original.platform} className="h-5 px-2" />
          <span className="truncate">{row.original.account}</span>
        </div>
      ) : dim("—"),
    }),
    col.accessor("model", { id: "model", header: "模型", meta: { className: "max-w-56" },
      cell: ({ getValue }) => <span className="block truncate font-mono text-xs" title={getValue()}>{getValue() || "—"}</span> }),
    col.accessor("duration_ms", { id: "duration", header: () => <span className="block text-right">耗时</span>, meta: { className: "text-right whitespace-nowrap" }, cell: ({ getValue }) => <Ms ms={getValue()} /> }),
    col.accessor("first_token_ms", { id: "first_token", header: () => <span className="block text-right">首字</span>, meta: { className: "text-right whitespace-nowrap" },
      cell: ({ getValue }) => getValue() != null ? <Ms ms={getValue()} /> : dim("—") }),
    col.accessor("tps", { id: "tps", header: () => <span className="block text-right" title="输出 token ÷ 总耗时（含首字等待）">整体速度</span>,
      meta: { className: "text-right whitespace-nowrap" },
      cell: ({ getValue }) => getValue() != null ? <span className="tabular-nums" title="端到端速度，含首字等待">{formatTPS(getValue())}</span> : dim("—") }),
    col.accessor("decode_tps", { id: "decode_tps", header: () => <span className="block text-right" title="首字后的生成速度估算（含推理 token）">生成速度</span>,
      meta: { className: "text-right whitespace-nowrap" },
      cell: ({ getValue }) => getValue() != null ? <span className="tabular-nums" title="首字后估算，含推理 token">{formatTPS(getValue())}</span> : dim("—") }),
    col.accessor("tokens", { id: "tokens", header: () => <span className="block text-right">Token · 缓存命中</span>, meta: { className: "text-right whitespace-nowrap" },
      cell: ({ getValue }) => <TokenCell tokens={getValue()} /> }),
    col.accessor("transport", { id: "transport", header: "方式", meta: { className: "whitespace-nowrap" },
      cell: ({ getValue }) => getValue() ? <ToneBadge tone="dim">{transportText[getValue()] ?? getValue()}</ToneBadge> : dim("—") }),
    col.display({ id: "result", header: "结果", cell: ({ row }) => <OutcomeBadge row={row.original} /> }),
    col.accessor("attempts", { id: "attempts", header: "尝试次数", meta: { className: "text-right tabular-nums" }, cell: ({ getValue }) => getValue() > 1 ? <span className="text-warning">{getValue()}</span> : getValue() }),
  ]
}
