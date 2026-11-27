/**
 * 设置表单（账号设置、插件设置共用）。接口见 options-form.tsx 的 OptionsFormProps：
 *   <OptionsForm schema={转换器的 schema} inherited={默认值} value={…} onChange={…} />
 * 账号设置保存时用 optionsText(value) 取要存的文本。两列表 MapTable 给推荐映射用；表格 RowsTable 也给账号的请求头用。
 * 改动列表 ChangeList 给保存确认框用（这次相对上次保存，每项一个 diff）。
 */
export { Control, Field, OptionsForm, type OptionsFormProps } from "@/components/options-form/options-form"
export { RowsTable } from "@/components/options-form/controls"
export { changedItems, type ChangedItem } from "@/components/options-form/changes"
export { ChangeList } from "@/components/options-form/change-list"
export { inheritedOf, optionsText } from "@/components/options-form/state"
export { MapTable } from "@/components/options-form/map-table"
export { brief, checkModelKey, fillOriginals, merge, ordered, prune, pruneLayer, same, type JSONSchema, type Layer } from "@/components/options-form/schema"
