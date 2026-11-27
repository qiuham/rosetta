// 订阅套餐的截图和文字检查（v4-plans，暂定）：模拟模式（npm run dev:mock）的账号页。
// 不连 rosetta，不发任何上游请求。用法：先起 npx vite --mode mock --port <端口>，再
//   node web/e2e/plan-shots.mjs <网页地址，例 http://127.0.0.1:18960> <截图目录> [调试口，默认 18962]
// 截：浅色、深色各一套——三家的卡片（ChatGPT、Claude、Antigravity；带套餐、到期标色）、列表布局、按套餐筛选以后。
// 断言：卡片标题行平台标签旁有套餐小标签；没认出套餐的号不显示；订阅到期一行和标色沿用 v4-cards；列表有“套餐”列；
// 按套餐筛选只剩这个套餐的号。不对就退出码 1。浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18962"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/plan-shots.mjs <网页地址> <截图目录> [调试口]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"
const fails = []
const check = (ok, what) => { console.log(ok ? "通过" : "失败", what); if (!ok) fails.push(what) }

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-plans-${cdp}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`http://127.0.0.1:${cdp}/json/version`)).ok) break
    } catch { /* 还没起来 */ }
    await new Promise((r) => setTimeout(r, 500))
  }
  return { b: await chromium.connectOverCDP(`http://127.0.0.1:${cdp}`), p }
}

// 号、截图名、要的套餐（null 是不显示）、订阅到期一行（null 是不显示；tone 是标色的类名片段）
const cards = [
  ["cx01", "ChatGPT-Pro20x", "Pro 20x", { re: /^订阅 \d\d-\d\d 到期$/, tone: "muted" }],
  ["cx04", "ChatGPT-Team-快到期", "Team", { re: /^订阅 2d1[23]h 后到期$/, tone: "amber" }],
  ["cx05", "ChatGPT-Pro5x-已过期", "Pro 5x", { re: /^订阅已过期$/, tone: "destructive" }],
  ["cl01", "Claude-Max20x", "Max 20x", null],
  ["cl02", "Claude-Team", "Team 6.25x", null],
  ["ag01", "Antigravity-Ultra", "Ultra", null],
  ["ag02", "Antigravity-Pro", "Pro", null],
  ["an01", "Claude-APIKey-无套餐", null, null],
]

const { b, p } = await open()
try {
  const ctx = b.contexts()[0] ?? await b.newContext()
  const page = await ctx.newPage()
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`${base}/admin/login`)
  await page.getByLabel("用户名").fill("ham") // 模拟数据的管理员；模拟模式不查密码
  await page.getByLabel("密码", { exact: true }).fill("x")
  await page.getByLabel("密码", { exact: true }).press("Enter")
  await page.waitForURL((u) => !u.pathname.endsWith("/login"), { timeout: 30000 })

  for (const theme of ["light", "dark"]) {
    await page.evaluate((t) => {
      localStorage.setItem("rosetta-theme", t)
      localStorage.setItem("rosetta.accounts.view", JSON.stringify({ layout: "cards" }))
    }, theme)
    await page.goto(`${base}/admin/accounts`)
    await page.locator('[data-account="cl02"]').waitFor({ timeout: 30000 })
    await page.waitForTimeout(800)
    for (const [id, name, plan, sub] of cards) {
      const card = page.locator(`[data-account="${id}"]`)
      await card.scrollIntoViewIfNeeded()
      await card.screenshot({ path: `${out}/${theme}-card-${id}-${name}.png` })
      if (theme !== "light") continue
      const tag = card.locator('[data-slot="card-header"] [data-slot="plan"]')
      if (plan === null) {
        check(await tag.count() === 0, `${id} 没认出套餐，不显示小标签`)
      } else {
        const got = (await tag.count()) ? await tag.innerText() : null
        // 小标签紧跟平台标签（同一行、在它右边）
        const next = (await tag.count()) ? await tag.evaluate((e) => e.previousElementSibling?.hasAttribute("data-platform-tag") ?? false) : false
        check(got === plan && next, `${id} 标题行平台标签旁的套餐：${JSON.stringify(got)}，要 ${plan}；紧跟平台标签 ${next}`)
      }
      const line = card.locator('[data-slot="subscription"]')
      if (sub === null) {
        check(await line.count() === 0, `${id} 不知道订阅到期，不显示这一行`)
      } else {
        const text = (await line.count()) ? await line.innerText() : ""
        const cls = (await line.count()) ? await line.getAttribute("class") ?? "" : ""
        check(sub.re.test(text) && cls.includes(sub.tone), `${id} 订阅到期：${JSON.stringify(text)}，标色 ${JSON.stringify(cls)}，要 ${sub.tone}`)
      }
    }
    await page.screenshot({ path: `${out}/${theme}-cards.png`, fullPage: false })

    // 按套餐筛选：选 Max 20x，只剩 cl01
    await page.getByRole("combobox", { name: "套餐" }).click()
    await page.getByRole("option", { name: "Max 20x" }).click()
    await page.waitForTimeout(400)
    const shown = await page.locator("[data-account]").evaluateAll((els) => els.map((e) => e.getAttribute("data-account")))
    check(theme !== "light" || JSON.stringify(shown) === JSON.stringify(["cl01"]), `按套餐 Max 20x 筛选以后：${JSON.stringify(shown)}`)
    await page.screenshot({ path: `${out}/${theme}-filter-max20x.png`, fullPage: false })
    await page.getByRole("combobox", { name: "套餐" }).click()
    await page.getByRole("option", { name: "全部套餐" }).click()

    await page.evaluate(() => localStorage.setItem("rosetta.accounts.view", JSON.stringify({ layout: "list", hidden: [] })))
    await page.goto(`${base}/admin/accounts`)
    await page.locator("table").waitFor({ timeout: 30000 })
    await page.waitForTimeout(800)
    if (theme === "light") {
      const heads = await page.locator("thead th").allInnerTexts()
      const at = heads.indexOf("套餐")
      check(at > heads.indexOf("平台") && heads.includes("订阅到期"), `列表有“套餐”“订阅到期”两列，套餐在平台后：${JSON.stringify(heads)}`)
      const cell = async (id) => (await page.locator("tbody tr").filter({ hasText: new RegExp(`^${id}`) }).locator("td").nth(at).innerText()).trim()
      check(await cell("cl01") === "Max 20x" && await cell("ag01") === "Ultra" && await cell("an01") === "—", "列表的套餐列：cl01 Max 20x、ag01 Ultra、an01 —")
    }
    await page.screenshot({ path: `${out}/${theme}-list.png`, fullPage: true })
  }
  console.log("截图放在", out)
} finally {
  await b.close().catch(() => {})
  p?.kill()
  // Windows 的 Edge：连调试口断开不会退出，按用户目录找出这次起的进程结束掉（不碰别的 Edge）。
  if (p) spawnSync("powershell.exe", ["-NoProfile", "-Command", `Get-CimInstance Win32_Process -Filter "Name='msedge.exe'" | ` +
    `Where-Object { $_.CommandLine -like '*rosetta-plans-${cdp}*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`], { cwd: "/mnt/c" })
}
if (fails.length) {
  console.log(`${fails.length} 项没通过`)
  process.exit(1)
}
