import { defaultSections, flatten, getAt, mergeValue, pruneLayer, same, type Item, type JSONSchema, type Layer } from "@/components/options-form/schema"

/** 改了的一项：哪一项、所在组的中文名、改前改后生效的值。 */
export type ChangedItem = { item: Item; section: string; before: unknown; after: unknown }

/**
 * 两份这一层的值（上次保存的 before、现在的 after）之间改了哪几项：两份都先去掉和默认一样的，再逐项比，
 * 改前改后写成生效的值（默认叠上这一层）。按组、组内先后排。保存确认框、未保存的项数用它。
 */
export function changedItems(schema: JSONSchema, inherited: Layer, before: Layer, after: Layer): ChangedItem[] {
  const b = pruneLayer(schema, before, inherited)
  const a = pruneLayer(schema, after, inherited)
  const titles = new Map((schema["x-sections"] ?? defaultSections).map((s) => [s.key, s.title]))
  const order = [...titles.keys()]
  return flatten(schema)
    .filter((it) => !same(getAt(b, it.path), getAt(a, it.path)))
    .sort((x, y) => order.indexOf(x.section) - order.indexOf(y.section))
    .map((it) => {
      const parent = getAt(inherited, it.path)
      return { item: it, section: titles.get(it.section) ?? "", before: mergeValue(it.schema, parent, getAt(b, it.path)), after: mergeValue(it.schema, parent, getAt(a, it.path)) }
    })
}
