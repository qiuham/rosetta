// 号卡片额度条的截图（v2-quota，暂定）：模拟模式（npm run dev:mock）的账号页，三家各截一张卡片，再点开 Google 卡片的“按模型”。
// 不连 rosetta，不发任何上游请求。用法：先起 npx vite --mode mock --port <端口>，再
//   node web/e2e/quota-shots.mjs <网页地址，例 http://127.0.0.1:18920> <截图目录> [调试口，默认 18922]
// 浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18922"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/quota-shots.mjs <网页地址> <截图目录> [调试口]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-quota-${cdp}`,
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
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.goto(`${base}/admin/login`)
  await page.getByLabel("用户名").fill("ham") // 模拟数据的管理员；模拟模式不查密码
  await page.getByLabel("密码", { exact: true }).fill("x")
  await page.getByLabel("密码", { exact: true }).press("Enter")
  await page.waitForURL((u) => !u.pathname.endsWith("/login"), { timeout: 30000 })
  await page.goto(`${base}/admin/accounts`)
  await page.locator('[data-account="ag01"]').waitFor({ timeout: 30000 })
  for (const [id, name] of [["cl02", "anthropic"], ["cx04", "openai"], ["ag02", "google"]]) {
    const card = page.locator(`[data-account="${id}"]`)
    await card.scrollIntoViewIfNeeded()
    await card.screenshot({ path: `${out}/${name}-${id}.png` })
    console.log("截图", `${out}/${name}-${id}.png`)
  }
  const ag = page.locator('[data-account="ag02"]')
  await ag.locator('[data-slot="quota-models"] button').click()
  await ag.screenshot({ path: `${out}/google-ag02-models.png` })
  console.log("截图", `${out}/google-ag02-models.png`)
} finally {
  await b.close().catch(() => {})
  p?.kill()
  // Windows 的 Edge：连调试口断开不会退出，按用户目录找出这次起的进程结束掉（不碰别的 Edge）。
  if (p) spawnSync("powershell.exe", ["-NoProfile", "-Command", `Get-CimInstance Win32_Process -Filter "Name='msedge.exe'" | ` +
    `Where-Object { $_.CommandLine -like '*rosetta-quota-${cdp}*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`], { cwd: "/mnt/c" })
}
