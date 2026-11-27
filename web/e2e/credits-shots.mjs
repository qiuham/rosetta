// 重置卡的截图（v3-credits，暂定；点数 11-27 去掉了）：模拟模式（npm run dev:mock）的账号页，有卡的、没有的各截一张卡片，
// 再截“更多”菜单、用卡确认框、结果提示。不连 rosetta，不发任何上游请求。用法：先起 npx vite --mode mock --port <端口>，再
//   node web/e2e/credits-shots.mjs <网页地址，例 http://127.0.0.1:18940> <截图目录> [调试口，默认 18942]
// 浏览器同 run.mjs：环境变量 E2E_BROWSER，默认 WSL 里 Windows 的 Edge。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import { chromium } from "playwright-core"

const [base, out, cdp = "18942"] = process.argv.slice(2)
if (!base || !out) throw new Error("用法：node web/e2e/credits-shots.mjs <网页地址> <截图目录> [调试口]")
fs.mkdirSync(out, { recursive: true })
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"

async function open() {
  if (!browserPath.endsWith(".exe")) return { b: await chromium.launch({ executablePath: browserPath, headless: true }) }
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const p = spawn(browserPath, ["--headless=new", `--remote-debugging-port=${cdp}`, `--user-data-dir=${winTemp}\\rosetta-credits-${cdp}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  for (let i = 0; i < 60; i++) {
    try {
      if ((await fetch(`http://127.0.0.1:${cdp}/json/version`)).ok) break
    } catch { /* 还没起来 */ }
    await new Promise((r) => setTimeout(r, 500))
  }
  return { b: await chromium.connectOverCDP(`http://127.0.0.1:${cdp}`), p }
}

// union 是两个元素合起来的框（截菜单连同卡片）。
async function union(a, b) {
  const x = await a.boundingBox()
  const y = await b.boundingBox()
  const left = Math.min(x.x, y.x) - 8
  const top = Math.min(x.y, y.y) - 8
  return { x: left, y: top, width: Math.max(x.x + x.width, y.x + y.width) - left + 8, height: Math.max(x.y + x.height, y.y + y.height) - top + 8 }
}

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
  await page.goto(`${base}/admin/accounts`)
  await page.locator('[data-account="ag01"]').waitFor({ timeout: 30000 })
  const shot = async (loc, name) => {
    await loc.scrollIntoViewIfNeeded()
    await loc.screenshot({ path: `${out}/${name}.png` })
    console.log("截图", `${out}/${name}.png`)
  }
  for (const [id, name] of [["cl01", "anthropic-cards"], ["cl02", "anthropic-none"], ["cx01", "openai-cards"], ["cx04", "openai-none"],
    ["ag01", "google-none"]]) {
    await shot(page.locator(`[data-account="${id}"]`), name)
  }
  const cl = page.locator('[data-account="cl01"]')
  await cl.scrollIntoViewIfNeeded()
  await cl.getByRole("button", { name: "cl01 的更多操作" }).click()
  const menu = page.getByRole("menu")
  await menu.waitFor()
  await page.waitForTimeout(300)
  await page.screenshot({ path: `${out}/menu.png`, clip: await union(cl, menu) })
  console.log("截图", `${out}/menu.png`)
  await page.getByRole("menuitem", { name: "使用重置卡" }).click()
  const dialog = page.getByRole("alertdialog")
  await dialog.waitFor()
  await page.waitForTimeout(300)
  await shot(dialog, "confirm")
  await dialog.getByRole("button", { name: "使用" }).click()
  const toast = page.locator("[data-sonner-toast]").filter({ hasText: "cl01" }).first()
  await toast.waitFor({ timeout: 10000 })
  await page.waitForTimeout(500)
  await shot(toast, "result-reset")
  await shot(cl, "anthropic-after")
  const cx = page.locator('[data-account="cx01"]')
  await cx.scrollIntoViewIfNeeded()
  await cx.getByRole("button", { name: "cx01 的更多操作" }).click()
  await page.getByRole("menuitem", { name: "使用重置卡" }).click()
  await page.getByRole("alertdialog").getByRole("button", { name: "使用" }).click()
  const t2 = page.locator("[data-sonner-toast]").filter({ hasText: "cx01" }).first()
  await t2.waitFor({ timeout: 10000 })
  await page.waitForTimeout(500)
  await shot(t2, "result-already-used")
} finally {
  await b.close().catch(() => {})
  p?.kill()
  // Windows 的 Edge：连调试口断开不会退出，按用户目录找出这次起的进程结束掉（不碰别的 Edge）。
  if (p) spawnSync("powershell.exe", ["-NoProfile", "-Command", `Get-CimInstance Win32_Process -Filter "Name='msedge.exe'" | ` +
    `Where-Object { $_.CommandLine -like '*rosetta-credits-${cdp}*' } | ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }`], { cwd: "/mnt/c" })
}
