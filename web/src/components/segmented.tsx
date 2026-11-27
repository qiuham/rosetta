import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"

/**
 * 几选一（shadcn ToggleGroup，连在一起的一排按钮）：筛选、时间范围、卡片 / 列表。总有一项选中，点已选的那项不取消。
 * 切换显示内容（例如几个客户端的说明）用 Tabs，不用它。
 * 例子：<Segmented label="时间范围" value={range} onChange={setRange} options={[{ value: "today", label: "今天" }]} />
 */
export function Segmented<T extends string>({ value, onChange, options, label }: {
  value: T
  onChange: (v: T) => void
  options: readonly { value: T; label: React.ReactNode; count?: number }[]
  label: string
}) {
  return (
    <ToggleGroup aria-label={label} variant="outline" spacing={0} value={[value]}
      onValueChange={(v) => { if (v[0]) onChange(v[0] as T) }}>
      {options.map((o) => (
        <ToggleGroupItem key={o.value} value={o.value} className="px-2.5">
          {o.label}
          {o.count !== undefined ? <span className="text-muted-foreground tabular-nums">{o.count}</span> : null}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
  )
}
