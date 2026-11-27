import { DiffView } from "@/components/options-form/diff-view"
import type { ChangedItem } from "@/components/options-form/changes"

/** 保存确认框里的改动：每项一块，标题“组 · 中文名”，下面是这一项的 diff（长文本按行、列表按项、表格按行、单个值改前 → 改后）。 */
export function ChangeList({ changes }: { changes: ChangedItem[] }) {
  return (
    <div className="flex max-h-[60svh] flex-col gap-4 overflow-y-auto" aria-label="改动">
      {changes.map((c) => (
        <section key={c.item.key} className="flex flex-col gap-1.5" data-change={c.item.key}>
          <h3 className="text-sm font-medium">
            <span className="text-muted-foreground">{c.section} · </span>{c.item.title}
          </h3>
          <DiffView schema={c.item.schema} before={c.before} after={c.after} />
        </section>
      ))}
    </div>
  )
}
