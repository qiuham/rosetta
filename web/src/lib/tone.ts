/** 状态徽章的几种颜色。和 traceboard 的状态徽章同一套。 */
export type Tone = "green" | "yellow" | "red" | "cyan" | "dim"

/** 状态码的颜色：2xx 绿，429 黄，0（客户端断开）灰，别的红。 */
export function statusTone(status: number): Tone {
  if (status >= 200 && status < 300) return "green"
  if (status === 429) return "yellow"
  if (status === 0) return "dim"
  return "red"
}
