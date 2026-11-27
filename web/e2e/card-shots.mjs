// 账号卡片、列表的截图和文字检查（v4-cards，暂定）：模拟模式（npm run dev:mock）的账号页。
// 不连 rosetta，不发任何上游请求。用法：先起 npx vite --mode mock --port <端口>，再
//   node web/e2e/card-shots.mjs <网页地址，例 http://127.0.0.1:18950> <截图目录> [调试口，默认 18952]
// 截：浅色、深色各一套——几种状态的卡片（有额度、5 小时没数据、按量计费、冷却中、刷新失败、要重新授权、订阅到期三种）、
// 宽窗口和窄窗口的卡片页、列表布局。顺带断言几处文字（短时间写法、两行额度条一样长），不对就退出码 1。
// 浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18952"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/card-shots.mjs <网页地址> <截图目录> [调试口]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"
const fails = []
const check = (ok, what) => { console.log(ok ? "通过" : "失败", what); if (!ok) fails.push(what) }

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-cards-${cdp}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`http://127.0.0.1:${cdp}/json/version`)).ok) break
    } catch { /* 还没起来 */ }
    await new Promise((r) => setTimeout(r, 500))
  }
  return { b: await chromium.connectOverCDP(`http://127.0.0.1:${cdp}`), p }
}

const states = [["cl02", "有额度"], ["cl01", "5小时无数据"], ["an01", "按量计费"], ["cx02", "冷却中"], ["ag02", "刷新失败"], ["cx03", "要重新授权"],
  ["cx01", "订阅到期"], ["cx04", "订阅快到期"], ["cx05", "订阅已过期"]]

const { b, p } = await open()
try {
  const ctx = b.contexts()[0] ?? await b.newContext()
  const page = await ctx.newPage()
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`${base}/admin/login`)
  await page.getByLabel("用户名").fill("ann") // 模拟数据的管理员；模拟模式不查密码
  await page.getByLabel("密码", { exact: true }).fill("x")
  await page.getByLabel("密码", { exact: true }).press("Enter")
  await page.waitForURL((u) => !u.pathname.endsWith("/login"), { timeout: 30000 })

  for (const theme of ["light", "dark"]) {
    await page.evaluate((t) => {
      localStorage.setItem("rosetta-theme", t)
      localStorage.setItem("rosetta.accounts.view", JSON.stringify({ layout: "cards" }))
    }, theme)
    await page.setViewportSize({ width: 1440, height: 1000 })
    await page.goto(`${base}/admin/accounts`)
    await page.locator('[data-account="cl02"]').waitFor({ timeout: 30000 })
    await page.waitForTimeout(800)
    for (const [id, name] of states) {
      const card = page.locator(`[data-account="${id}"]`)
      await card.scrollIntoViewIfNeeded()
      await card.screenshot({ path: `${out}/${theme}-card-${id}-${name}.png` })
    }
    await page.screenshot({ path: `${out}/${theme}-cards-wide.png`, fullPage: false })

    if (theme === "light") {
      // 两行额度条一样长、起点一样（cl01 的 5 小时没数据）。
      for (const id of ["cl01", "cl02"]) {
        const bars = await page.locator(`[data-account="${id}"] [data-slot="quota"] [data-slot="progress"]`).evaluateAll((els) => els.map((e) => { const r = e.getBoundingClientRect(); return [Math.round(r.left), Math.round(r.width)] }))
        check(bars.length >= 2 && bars.every((x) => x[0] === bars[0][0] && x[1] === bars[0][1]), `${id} 两行额度条起点、宽度一样：${JSON.stringify(bars)}`)
      }
      const cl01 = await page.locator('[data-account="cl01"] [data-slot="quota"]').innerText()
      check(/—/.test(cl01), `cl01 的 5 小时没数据写 —：${JSON.stringify(cl01)}`)
      const cl02 = await page.locator('[data-account="cl02"] [data-slot="quota"]').innerText()
      check(/\b\dd\d{1,2}h\b|\b\dd\b/.test(cl02) && /\b1h\d{1,2}m\b|\b1h\b/.test(cl02), `cl02 重置时间是短写法（4d…h、1h…m）：${JSON.stringify(cl02)}`)
      check(!/天|小时后|分钟后/.test(cl02), "cl02 额度里没有“天”“小时后”这种长写法")
      const tok = await page.locator('[data-account="cl02"] [data-slot="token-line"]').innerText()
      check(/令牌 (\d+d(\d+h)?|\d+h(\d+m)?|\d+m) 后过期/.test(tok), `令牌一行是短写法：${JSON.stringify(tok)}`)
      const stats = await page.locator('[data-account="cl02"] [data-slot="today-stats"] [data-slot="stat"]').count()
      check(stats === 2, `今日 Token 和缓存命中是两个独立的小项：${stats} 个`)
      const subs = {}
      for (const id of ["cx01", "cx04", "cx05", "cl02"]) {
        const l = page.locator(`[data-account="${id}"] [data-slot="subscription"]`)
        subs[id] = (await l.count()) ? [await l.innerText(), await l.getAttribute("class")] : null
      }
      check(/^订阅 \d\d-\d\d 到期$/.test(subs.cx01?.[0] ?? ""), `订阅还早写日期：${JSON.stringify(subs.cx01?.[0])}`)
      check(/^订阅 2d1[23]h 后到期$/.test(subs.cx04?.[0] ?? "") && /amber/.test(subs.cx04?.[1] ?? ""), `订阅 7 天内写剩多久、标黄：${JSON.stringify(subs.cx04)}`)
      check(subs.cx05?.[0] === "订阅已过期" && /destructive/.test(subs.cx05?.[1] ?? ""), `订阅过了写已过期、标红：${JSON.stringify(subs.cx05)}`)
      check(subs.cl02 === null, "不知道订阅到期的号不显示这一行")
      const cool = await page.locator('[data-account="cx02"]').innerText()
      check(/冷却中 · \d+m 后恢复/.test(cool), `冷却中写短时间：${JSON.stringify(cool.split("\n").find((l) => l.includes("冷却")))}`)
    }

    await page.setViewportSize({ width: 820, height: 1100 })
    await page.waitForTimeout(400)
    await page.screenshot({ path: `${out}/${theme}-cards-narrow.png`, fullPage: false })
    await page.setViewportSize({ width: 390, height: 1000 })
    await page.waitForTimeout(400)
    const c = page.locator('[data-account="cl02"]')
    await c.scrollIntoViewIfNeeded()
    await c.screenshot({ path: `${out}/${theme}-card-phone-cl02.png` })

    await page.setViewportSize({ width: 1440, height: 1000 })
    await page.evaluate(() => localStorage.setItem("rosetta.accounts.view", JSON.stringify({ layout: "list", hidden: [] })))
    await page.goto(`${base}/admin/accounts`)
    await page.locator("table").waitFor({ timeout: 30000 })
    await page.waitForTimeout(800)
    await page.screenshot({ path: `${out}/${theme}-list.png`, fullPage: true })
  }
  console.log("截图放在", out)
} finally {
  await b.close().catch(() => {})
  p?.kill()
  // Windows 的 Edge：连调试口断开不会退出，按用户目录找出这次起的进程结束掉（不碰别的 Edge）。
  if (p) spawnSync("powershell.exe", ["-NoProfile", "-Command", `Get-CimInstance Win32_Process -Filter "Name='msedge.exe'" | ` +
    `Where-Object { $_.CommandLine -like '*rosetta-cards-${cdp}*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`], { cwd: "/mnt/c" })
}
if (fails.length) {
  console.log(`${fails.length} 项没通过`)
  process.exit(1)
}
