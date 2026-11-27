// 账号卡片统计行（今日 Token、缓存命中、重置卡）的对齐检查和截图（v5-deepseek，暂定）：模拟模式（npm run dev:mock）的账号页。
// 不连 rosetta，不发任何上游请求。用法：先起 npx vite --mode mock --port <端口>，再
//   node web/e2e/stats-shots.mjs <网页地址，例 http://127.0.0.1:18900> <截图目录> [调试口，默认 18902] [文件名前缀，例 before]
// 截：浅色、深色、窄窗口（400 像素）下有重置卡的号（cl01）的卡片。检查：统计行每一项的文字（标签、数字）和重置卡的图标竖直方向
// 居中对齐（中线相差不到 1 像素），相邻两项的间距一样。不对就退出码 1。
// 浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18902", prefix = "after"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/stats-shots.mjs <网页地址> <截图目录> [调试口] [文件名前缀]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"
const fails = []
const check = (ok, what) => { console.log(ok ? "通过" : "失败", what); if (!ok) fails.push(what) }

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-stats-${cdp}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`http://127.0.0.1:${cdp}/json/version`)).ok) break
    } catch { /* 还没起来 */ }
    await new Promise((r) => setTimeout(r, 500))
  }
  return { b: await chromium.connectOverCDP(`http://127.0.0.1:${cdp}`), p }
}

/** 统计行里每一项：每个可见的叶子（文字 span、图标 svg）的竖直中线，和项的左右边。 */
const measure = (row) => row.evaluate((el) => [...el.children].map((item) => {
  const r = item.getBoundingClientRect()
  const leaves = [...item.querySelectorAll("span, svg")].filter((x) => x.tagName === "svg" || x.children.length === 0)
  return { left: r.left, right: r.right, mids: leaves.map((x) => { const b = x.getBoundingClientRect(); return b.top + b.height / 2 }) }
}))

const { b, p } = await open()
try {
  const ctx = b.contexts()[0] ?? await b.newContext()
  const page = await ctx.newPage()
  await page.goto(`${base}/admin/login`)
  await page.getByLabel("用户名").fill("ann") // 模拟数据的管理员；模拟模式不查密码
  await page.getByLabel("密码", { exact: true }).fill("x")
  await page.getByLabel("密码", { exact: true }).press("Enter")
  await page.waitForURL((u) => !u.pathname.endsWith("/login"), { timeout: 30000 })
  for (const [theme, width] of [["light", 1440], ["dark", 1440], ["light", 400]]) {
    await page.evaluate((t) => {
      localStorage.setItem("rosetta-theme", t)
      localStorage.setItem("rosetta.accounts.view", JSON.stringify({ layout: "cards" }))
    }, theme)
    await page.setViewportSize({ width, height: 1000 })
    await page.goto(`${base}/admin/accounts`)
    const card = page.locator('[data-account="cl01"]')
    await card.waitFor({ timeout: 30000 })
    await page.waitForTimeout(800)
    await card.scrollIntoViewIfNeeded()
    const name = `${prefix}-${theme}-${width}`
    await card.screenshot({ path: `${out}/${name}-card.png` })
    await card.locator('[data-slot="today-stats"]').screenshot({ path: `${out}/${name}-stats.png` })
    const items = await measure(card.locator('[data-slot="today-stats"]'))
    const mids = items.flatMap((x) => x.mids)
    const spread = Math.max(...mids) - Math.min(...mids)
    check(items.length === 3 && spread < 1, `${name}：统计行 ${items.length} 项的中线相差 ${spread.toFixed(2)} 像素`)
    const gaps = items.slice(1).map((x, i) => Math.round((x.left - items[i].right) * 10) / 10)
    check(gaps.every((g) => g === gaps[0]), `${name}：相邻两项的间距一样：${JSON.stringify(gaps)}`)
  }
} finally {
  await b.close().catch(() => undefined)
  p?.kill()
}
if (fails.length) {
  console.log("没通过：", fails)
  process.exit(1)
}
