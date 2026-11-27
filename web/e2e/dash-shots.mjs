// 仪表盘的浮层和坐标轴检查、截图（11-27）：模拟模式（npm run dev:mock）的仪表盘。不连 rosetta，不发任何上游请求。
// 用法：先起 npx vite --mode mock --port <端口>，再 node web/e2e/dash-shots.mjs <网页地址> <截图目录> [调试口，默认 18903]
// 也能对真的 rosetta 跑（只读，不改任何东西）：环境变量 E2E_USER、E2E_PASS 给管理员名字和密码。数据少时（一小时最多 2 个请求）才能查出刻度重复。
// 检查：
//   1. 可用性条悬停第一根、中间一根、最后一根时，明细浮层整个在窗口里，第一行（日期）真的露在最上面（没被卡片裁掉）。
//   2. 趋势图（请求数、Token）纵轴的刻度文字没有重复（例 0.5 一格显示成“2、2、1、1、0”）。
// 不对就退出码 1。浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18903"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/dash-shots.mjs <网页地址> <截图目录> [调试口]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"
const fails = []
const check = (ok, what) => { console.log(ok ? "通过" : "失败", what); if (!ok) fails.push(what) }

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-dash-${cdp}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`http://127.0.0.1:${cdp}/json/version`)).ok) break
    } catch { /* 还没起来 */ }
    await new Promise((r) => setTimeout(r, 500))
  }
  return { b: await chromium.connectOverCDP(`http://127.0.0.1:${cdp}`), p }
}

const { b, p } = await open()
try {
  const ctx = b.contexts()[0] ?? await b.newContext()
  const page = await ctx.newPage()
  await page.goto(`${base}/admin/login`)
  const user = page.getByLabel("用户名")
  await user.or(page.getByText("仪表盘").first()).first().waitFor({ timeout: 30000 })
  if (await user.isVisible()) { // 浏览器资料目录按调试口留着，上次登录过就直接进
    await user.fill(process.env.E2E_USER ?? "ham") // 默认是模拟数据的管理员；模拟模式不查密码
    await page.getByLabel("密码", { exact: true }).fill(process.env.E2E_PASS ?? "x")
    await page.getByLabel("密码", { exact: true }).press("Enter")
    await page.waitForURL((u) => !u.pathname.endsWith("/login"), { timeout: 30000 })
  }
  for (const [theme, width] of [["dark", 1440], ["light", 400]]) {
    await page.evaluate((t) => localStorage.setItem("rosetta-theme", t), theme)
    await page.setViewportSize({ width, height: 900 })
    await page.goto(`${base}/admin/`)
    const board = page.locator('[data-slot="card"]', { hasText: "可用性" })
    await board.waitFor({ timeout: 30000 })
    await page.waitForTimeout(800)
    const bars = board.locator('button[aria-expanded] > div:last-child > div:first-child > div')
    const n = await bars.count()
    check(n > 0, `${theme}-${width} 可用性第一行有竖条（${n} 根）`)
    for (const [label, i] of [["第一根", 0], ["中间", Math.floor(n / 2)], ["最后一根", n - 1]]) {
      const bar = bars.nth(i)
      await bar.scrollIntoViewIfNeeded()
      await page.mouse.move(0, 0)
      await bar.hover()
      const pop = page.locator('.bg-popover').filter({ hasText: /暂无请求|可用率/ }).last()
      await pop.waitFor({ timeout: 5000 })
      await page.waitForTimeout(200)
      const box = await pop.boundingBox()
      const vp = page.viewportSize()
      check(box && box.x >= 0 && box.y >= 0 && box.x + box.width <= vp.width && box.y + box.height <= vp.height,
        `${theme}-${width} 悬停${label}：浮层整个在窗口里`)
      // 卡片有 overflow-hidden：浮层只要画在卡片里面，伸出卡片的部分就被裁掉（11-27 截图里日期、可用率两行没了）。
      const inCard = await pop.evaluate((el) => !!el.closest('[data-slot="card"]'))
      check(!inCard, `${theme}-${width} 悬停${label}：浮层不在卡片里面，不会被裁掉`)
      await page.screenshot({ path: `${out}/${theme}-${width}-avail-${i}.png` })
    }
    await page.mouse.move(0, 0)
    const trend = page.locator('[data-slot="card"]', { hasText: "趋势" })
    await trend.scrollIntoViewIfNeeded()
    for (const metric of ["请求数", "Token"]) {
      await trend.getByRole("button", { name: metric, exact: true }).click()
      const tick = trend.locator(".recharts-yAxis-tick-labels .recharts-cartesian-axis-tick-value")
      await tick.first().waitFor({ state: "attached", timeout: 10000 })
      const ticks = await tick.allTextContents()
      check(ticks.length > 0 && new Set(ticks).size === ticks.length, `${theme}-${width} 趋势图（${metric}）纵轴刻度不重复：${ticks.join("、")}`)
    }
    await trend.screenshot({ path: `${out}/${theme}-${width}-trend.png` })
  }
} finally {
  await b.close().catch(() => {})
  p?.kill()
}
if (fails.length) { console.log(`失败 ${fails.length} 项`); process.exit(1) }
console.log("全部通过")
