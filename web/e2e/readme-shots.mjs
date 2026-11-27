// README 的截图（11-27）：模拟模式（npm run dev:mock）的几页，浅色、深色各一张，1440 × 900。不连 rosetta，数据都是假的。
// 用法：先起 npx vite --mode mock --port <端口>，再 node web/e2e/readme-shots.mjs <网页地址> <截图目录，例 docs/images> [调试口，默认 18906]
// 浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18906"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/readme-shots.mjs <网页地址> <截图目录> [调试口]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-readme-${cdp}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`http://127.0.0.1:${cdp}/json/version`)).ok) break
    } catch { /* 还没起来 */ }
    await new Promise((r) => setTimeout(r, 500))
  }
  return { b: await chromium.connectOverCDP(`http://127.0.0.1:${cdp}`), p }
}

const pages = [["dashboard", "/admin/"], ["accounts", "/admin/accounts"], ["plugins", "/admin/plugins"], ["requests", "/admin/requests"]]
const { b, p } = await open()
try {
  const ctx = b.contexts()[0] ?? await b.newContext()
  const page = await ctx.newPage()
  await page.goto(`${base}/admin/login`)
  const user = page.getByLabel("用户名")
  await user.or(page.getByText("仪表盘").first()).first().waitFor({ timeout: 30000 })
  if (await user.isVisible()) {
    await user.fill("ann") // 模拟数据的管理员；模拟模式不查密码
    await page.getByLabel("密码", { exact: true }).fill("x")
    await page.getByLabel("密码", { exact: true }).press("Enter")
    await page.waitForURL((u) => !u.pathname.endsWith("/login"), { timeout: 30000 })
  }
  await page.setViewportSize({ width: 1440, height: 900 })
  for (const theme of ["light", "dark"]) {
    await page.evaluate((t) => {
      localStorage.setItem("rosetta-theme", t)
      localStorage.setItem("rosetta.accounts.view", JSON.stringify({ layout: "cards" }))
    }, theme)
    for (const [name, path] of pages) {
      await page.goto(`${base}${path}`)
      await page.waitForLoadState("networkidle")
      await page.waitForTimeout(1200)
      if (name === "dashboard") { // 刚过零点时“今天”几乎没数据：截 7 天的
        await page.getByRole("button", { name: "7 天", exact: true }).click()
        await page.waitForTimeout(1200)
      }
      await page.screenshot({ path: `${out}/${name}-${theme}.png` })
      console.log("截了", `${name}-${theme}.png`)
    }
  }
} finally {
  await b.close().catch(() => {})
  p?.kill()
}
