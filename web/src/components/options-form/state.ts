import { merge, type JSONSchema, type Layer } from "@/components/options-form/schema"

/**
 * 要保存的文本：表单里这一层写了的项写成 JSON（JSON 是 YAML 的子集，后端照 YAML 读）；什么都没写是空串。
 * 例：{model_map: {"claude-opus-*": "gemini-4-neon-high"}} → '{"model_map":{"claude-opus-*":"gemini-4-neon-high"}}'。
 */
export function optionsText(v: Layer) {
  return Object.keys(v).length ? JSON.stringify(v) : ""
}

/** 第 1 层默认值叠上第 2 层插件设置：号的设置表单的“上一层”。错误表按行合并（照后端）。 */
export function inheritedOf(schema: JSONSchema | undefined, defaults: Layer | undefined, pluginOptions: unknown) {
  return merge(schema ?? {}, defaults, (pluginOptions ?? null) as Layer | null)
}
