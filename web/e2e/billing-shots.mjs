// 额度条颜色、API key 号计费卡、列表余额列的截图和检查（v4-billing，暂定）：模拟模式（npm run dev:mock）的账号页。
// 不连 rosetta，不发任何上游请求。用法：先起 npx vite --mode mock --port <端口>，再
//   node web/e2e/billing-shots.mjs <网页地址，例 http://127.0.0.1:18990> <截图目录> [调试口，默认 18992]
// 截浅色、深色各一套：几种用量的额度条、API key 号计费卡（余额够、偏低、不足、没查过）、按量计费、订阅 5 天后到期、列表。
// 断言：四档颜色各不相同、同档同色；余额写法和标色；查询额度后余额更新；列表余额列。不对就退出码 1。
// 浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18992"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/billing-shots.mjs <网页地址> <截图目录> [调试口]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"
const fails = []
const check = (ok, what) => { console.log(ok ? "通过" : "失败", what); if (!ok) fails.push(what) }

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-billing-${cdp}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`http://127.0.0.1:${cdp}/json/version`)).ok) break
    } catch { /* 还没起来 */ }
    await new Promise((r) => setTimeout(r, 500))
  }
  return { b: await chromium.connectOverCDP(`http://127.0.0.1:${cdp}`), p }
}


// 额度条：几种用量（cl01 43% 绿、cx04 52% 黄、cx04 78% 黄、cx02 88% 红、cl02 91% 红、cx02 100% 深红）；
// API key 号：ds01 余额够、ds04 偏低（黄）、ds05 不足（红）、ds03 没查过、zp01 没有余额查询（按量计费，平台暂无插件、已停用）；cx06 订阅 5 天后到期（7 天内标黄）。
const shotsOf = [["cl01", "额度-少"], ["cx04", "额度-过半"], ["cl02", "额度-快满"], ["cx02", "额度-满了"],
  ["ds01", "余额-够"], ["ds04", "余额-偏低"], ["ds05", "余额-不足"], ["ds03", "余额-没查过"], ["zp01", "按量计费"], ["cx06", "订阅-5天"]]

/** 一张卡片里每行额度条：[百分比文字, 条的颜色类]。 */
const bars = (page, id) => page.locator(`[data-account="${id}"] [data-slot="usage-row"]`).evaluateAll((rows) => rows.map((r) => {
  const ind = r.querySelector('[data-slot="progress-indicator"]')
  const color = ind ? getComputedStyle(ind).backgroundColor : ""
  return [r.querySelector("span.text-right")?.textContent ?? "", color]
}))

const { b, p } = await open()
try {
  const ctx = b.contexts()[0] ?? await b.newContext()
  const page = await ctx.newPage()
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`${base}/admin/login`)
  await page.getByLabel("用户名").fill("ham")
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
    for (const [id, name] of shotsOf) {
      const card = page.locator(`[data-account="${id}"]`)
      await card.scrollIntoViewIfNeeded()
      await card.screenshot({ path: `${out}/${theme}-card-${id}-${name}.png` })
    }

    // 四档颜色（照算出来的颜色比：同一档同色，不同档不同色）
    const all = Object.fromEntries(await Promise.all(["cl01", "cx04", "cl02", "cx02"].map(async (id) => [id, await bars(page, id)])))
    const colorOf = (id, pct) => all[id].find((x) => x[0] === pct)?.[1]
    const green = colorOf("cl01", "43%"), amber = colorOf("cx04", "52%"), red = colorOf("cl02", "91%"), deep = colorOf("cx02", "100%")
    check(green && amber && red && deep && new Set([green, amber, red, deep]).size === 4, `${theme}：四档颜色各不相同：${JSON.stringify({ green, amber, red, deep })}`)
    check(colorOf("cx04", "78%") === amber, `${theme}：78% 和 52% 同是黄`)
    check(colorOf("cx02", "88%") === red, `${theme}：88% 和 91% 同是红`)

    if (theme === "light") {
      const val = async (id) => {
        const l = page.locator(`[data-account="${id}"] [data-slot="balance"]`)
        return (await l.count()) ? await l.innerText() : null
      }
      const cls = async (id) => page.locator(`[data-account="${id}"] [data-slot="balance-value"]`).getAttribute("class")
      const ds01 = await val("ds01"), ds04 = await val("ds04"), ds05 = await val("ds05"), ds03 = await val("ds03")
      check(/¥ 23\.50/.test(ds01 ?? "") && /\d\d-\d\d \d\d:\d\d/.test(ds01 ?? "") && !/amber|red/.test(await cls("ds01")), `余额够：${JSON.stringify(ds01)}`)
      check(/¥ 6\.42/.test(ds04 ?? "") && /余额偏低/.test(ds04 ?? "") && /amber/.test(await cls("ds04")), `余额偏低标黄：${JSON.stringify(ds04)}`)
      check(/\$ 0\.31/.test(ds05 ?? "") && /余额不足/.test(ds05 ?? "") && /red/.test(await cls("ds05")), `余额不足标红：${JSON.stringify(ds05)}`)
      check(/—/.test(ds03 ?? "") && /未查询/.test(ds03 ?? ""), `没查过：${JSON.stringify(ds03)}`)
      check(await val("zp01") === null && /按量计费/.test(await page.locator('[data-account="zp01"] [data-slot="quota"]').innerText()), "智谱没有余额接口，写按量计费")
      const sub = page.locator('[data-account="cx06"] [data-slot="subscription"]')
      check(/^订阅 5d(\d{1,2}h)? 后到期$/.test(await sub.innerText()) && /amber/.test(await sub.getAttribute("class") ?? ""), `订阅 5 天后到期标黄：${await sub.innerText()}`)

      // “更多”菜单：有余额接口的 API key 号有“查询额度”，智谱没有；点了以后余额更新、提示写余额
      await page.locator('[data-account="ds03"]').getByRole("button", { name: "ds03 的更多操作" }).click()
      await page.getByRole("menuitem", { name: "查询额度" }).click()
      await page.getByText("ds03：余额 ¥ 18.00").waitFor({ timeout: 10000 })
      await page.locator('[data-account="ds03"] [data-slot="balance"]').getByText("¥ 18.00").waitFor({ timeout: 10000 })
      check(true, "ds03 查询额度后显示 ¥ 18.00")
      await page.keyboard.press("Escape")
      await page.locator('[data-account="zp01"]').getByRole("button", { name: "zp01 的更多操作" }).click()
      check(await page.getByRole("menuitem", { name: "查询额度" }).count() === 0, "智谱的更多菜单里没有查询额度")
      await page.keyboard.press("Escape")
    }

    // 仪表盘：Token 数写 K、M，可用性的时间范围写 90d、24h
    await page.goto(`${base}/admin/`)
    await page.getByText("可用性").first().waitFor({ timeout: 30000 })
    await page.waitForTimeout(1200)
    await page.screenshot({ path: `${out}/${theme}-dashboard.png`, fullPage: true })
    if (theme === "light") {
      const txt = await page.locator("main").first().innerText()
      check(!/\d 万/.test(txt) && /\d(\.\d)?[KM]\b/.test(txt), "仪表盘的数写 K、M，不写万")
    }

    await page.evaluate(() => localStorage.setItem("rosetta.accounts.view", JSON.stringify({ layout: "list", hidden: ["concurrency", "expires", "created"], pageSize: 50 })))
    await page.goto(`${base}/admin/accounts`)
    await page.locator("table").waitFor({ timeout: 30000 })
    await page.waitForTimeout(800)
    await page.screenshot({ path: `${out}/${theme}-list.png`, fullPage: true })
    if (theme === "light") {
      const head = await page.locator("thead").innerText()
      check(/余额/.test(head), "列表有余额列")
      const row = await page.locator("tr", { has: page.getByText("ds04", { exact: true }) }).locator('[data-slot="balance-value"]')
      check(/¥ 6\.42/.test(await row.innerText()) && /amber/.test(await row.getAttribute("class") ?? ""), "列表里 ds04 余额标黄")
    }
  }
  console.log("截图放在", out)
} finally {
  await b.close().catch(() => {})
  p?.kill()
  // Windows 的 Edge：连调试口断开不会退出，按用户目录找出这次起的进程结束掉（不碰别的 Edge）。
  if (p) spawnSync("powershell.exe", ["-NoProfile", "-Command", `Get-CimInstance Win32_Process -Filter "Name='msedge.exe'" | ` +
    `Where-Object { $_.CommandLine -like '*rosetta-billing-${cdp}*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`], { cwd: "/mnt/c" })
}
if (fails.length) {
  console.log(`${fails.length} 项没通过`)
  process.exit(1)
}
