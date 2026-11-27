/**
 * 把后端回的错误原文（例 `Get "http://…": proxyconnect tcp: dial tcp 127.0.0.1:1080: connect: connection refused`）
 * 归成一句中文短话，卡片、测试连接结果、刷新令牌失败都用这一个函数；原文另外收起来给人展开看。
 * 按先后匹配，先中先用。认不出时：原文本来就是不长的中文（例“授权已撤销”）照用，否则写“其他错误”。
 * status 是上游回的状态码（知道时给，例测试连接的结果）：原文里没写状态码时按它认。
 * 例：errorBrief('… proxyconnect tcp: …') → "代理连不上"；errorBrief('GET … 回 401：…') → "令牌无效"；
 * errorBrief("this key cannot use this model", 403) → "没有权限"。
 */
const rules: Array<[RegExp, string]> = [
  [/proxyconnect|socks connect|proxy/i, "代理连不上"],
  [/\b401\b|unauthori[sz]ed|authentication_error|invalid[ _-]?(x-)?api[ _-]?key|invalid_token|invalid_grant|token (is )?(expired|revoked)/i, "令牌无效"],
  [/\b403\b|forbidden|permission/i, "没有权限"],
  [/\b429\b|rate.?limit|too many requests/i, "请求太多"],
  [/\b404\b|not found/i, "地址不对"],
  [/\b5\d\d\b|overloaded|internal server error|bad gateway|service unavailable/i, "服务出错"],
  [/timeout|deadline exceeded|timed out/i, "连接超时"],
  [/no such host|connection refused|connection reset|dial tcp|\bEOF\b|tls:|x509|network is unreachable/i, "连不上服务"],
]

export function errorBrief(raw: string, status = 0): string {
  const s = raw.trim()
  if (!s) return ""
  const withStatus = status ? `${status} ${s}` : s
  for (const [re, text] of rules) if (re.test(withStatus)) return text
  return s.length <= 20 && /[一-鿿]/.test(s) && !/https?:\/\//.test(s) ? s : "其他错误"
}
