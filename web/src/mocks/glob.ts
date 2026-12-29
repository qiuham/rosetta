/**
 * 模型匹配模式的通配：同 Go 的 path.Match。* 是任意一段不含 / 的字符，? 是一个，[…] 是字符集合，\\ 是转义。
 * 写错了（[ 没闭合、末尾是 \\）回 null。
 */
export function glob(pattern: string): RegExp | null {
  const esc = (c: string) => c.replace(/[^A-Za-z0-9_/-]/g, (x) => `\\${x}`)
  let re = "^"
  for (let i = 0; i < pattern.length; i++) {
    const c = pattern[i]
    if (c === "*") re += "[^/]*"
    else if (c === "?") re += "[^/]"
    else if (c === "\\") {
      if (i + 1 >= pattern.length) return null
      re += esc(pattern[++i])
    } else if (c === "[") {
      let j = i + 1
      if (pattern[j] === "^") j++
      if (pattern[j] === "]") j++
      while (j < pattern.length && pattern[j] !== "]") j++
      if (j >= pattern.length) return null
      re += pattern.slice(i, j + 1)
      i = j
    } else re += esc(c)
  }
  return new RegExp(`${re}$`)
}

/** 模型名对不对得上模式（同后端匹配规则的写法）。 */
export function matches(pattern: string, model: string): boolean {
  return glob(pattern)?.test(model) ?? false
}
