// 转发（v5-deepseek，暂定名）：e2e 把 rosetta 放进断网的网络命名空间（scripts/offline.sh）里跑，浏览器、假上游在本机的命名空间。
// 两个命名空间之间只靠 Unix 套接字（文件系统共用）接通，本脚本把 TCP 和 Unix 套接字对接起来。
//
// 用法：node relay.mjs <规则>…，每条规则写成 “tcp:<端口>=>unix:<路径>” 或 “unix:<路径>=>tcp:<端口>”：
// 左边是在哪听（TCP 只听 127.0.0.1），右边是收到连接后连到哪。例：
//   命名空间里：unix:/tmp/e/in.sock=>tcp:18810（外面经 in.sock 进来，连 rosetta）、tcp:18811=>unix:/tmp/e/up.sock（rosetta 连假上游）
// run.mjs 也 import 本文件的 relay 函数在本机这边起对端。
import fs from "node:fs"
import net from "node:net"
import { fileURLToPath } from "node:url"

/** 解析一端：tcp:18810 → {port: 18810}；unix:/x.sock → {path: "/x.sock"}。 */
function end(s) {
  const [kind, v] = [s.slice(0, s.indexOf(":")), s.slice(s.indexOf(":") + 1)]
  if (kind === "tcp") return { port: Number(v), host: "127.0.0.1" }
  if (kind === "unix") return { path: v }
  throw new Error(`转发规则写错了：${s}`)
}

/** relay 按一条规则起转发，返回 net.Server（已经在听）。 */
export function relay(rule) {
  const [from, to] = rule.split("=>").map(end)
  if (from.path) fs.rmSync(from.path, { force: true })
  const srv = net.createServer((a) => {
    const b = net.connect(to)
    a.pipe(b)
    b.pipe(a)
    const close = () => { a.destroy(); b.destroy() }
    a.on("error", close)
    b.on("error", close)
    a.on("close", close)
    b.on("close", close)
  })
  return new Promise((resolve, reject) => {
    srv.once("error", reject)
    srv.listen(from.path ? { path: from.path } : { port: from.port, host: from.host }, () => resolve(srv))
  })
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  for (const r of process.argv.slice(2)) await relay(r)
  console.log("转发起来了：", process.argv.slice(2).join("，"))
}
