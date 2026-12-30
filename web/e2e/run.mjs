// 管理网页的端到端检查（暂定名，scripts/e2e-web.sh 调它）。全程合成数据，不连任何真上游。
//
// 步骤：
//   1. 在临时目录写配置：插件 anthropic 的插件设置（base_url 指向本脚本起的假上游，模型白名单 claude-*）。
//   2. 用命令行加 api key 号 ak01（假 key）；起假上游和 rosetta serve（端口 18800-18999）。
//   3. 无头浏览器打开管理网页：还没有管理员，页面说明怎么用命令建；用命令建管理员 admin（密码从标准输入给），刷新。
//   4. 登录 → 建 key（从弹窗读出原文）→ 用这个 key 发一条 POST /v1/messages（假上游回）→ 请求记录页看到这一条。
//   5. 账号页：加号对话框 5 步加一个 API key 号 ak02 → 用 key 发一条请求 →
//      ak02 的卡片上今天的 token 从 0 变成 103；“设置”对话框改备注，保存前看到改动再确认；登录加号走到第 4 步（只生成登录地址）；
//      测试连接：一个号通、一个号不通（假上游回 403）、3 个号批量测，请求记录里标成测试。
//   6. 顺带把侧边栏每一页、几个弹窗点一遍，记下页面上的报错、失败的接口、浏览器控制台的错误，截图。最后登出。
//
// 环境变量：
//   ROSETTA_BIN       rosetta 程序，默认仓库根的 ./rosetta（scripts/e2e-web.sh 先编好）
//   E2E_BROWSER       浏览器程序的路径（Chrome、Chromium、Edge）。以 .exe 结尾时当作 WSL 里的 Windows 浏览器：
//                     本脚本起它并用 CDP 连上（要 WSL 的 mirrored 网络）。默认 Windows 的 Edge。
//   E2E_SHOTS         截图目录，默认临时目录下的 shots/（成功时跟临时目录一起删）
//   E2E_PORT          rosetta 的端口，默认 18810；假上游用它加 1，浏览器调试口用它加 2（都在 18801-18999 里）
//   E2E_KEEP=1        结束时不删临时目录
// rosetta 一律带 ROSETTA_TEST_LOOPBACK_ONLY=1 起：只准连本机，连外网时报“测试不准连外网”（sdk/netguard）。
// 另外（v5-deepseek，用户 11-27 定）：rosetta 和它的命令行都在断网的网络命名空间里跑（scripts/offline.sh，只有本机回环），
// 本机的真代理（例 127.0.0.1:7897）、外网都连不到。浏览器（Windows 的 Edge）和本脚本的假上游在本机的命名空间，
// 两边经 Unix 套接字接通（relay.mjs）：浏览器 → 本机 127.0.0.1:E2E_PORT → in.sock → 命名空间里的 rosetta；
// rosetta → 命名空间里 127.0.0.1:E2E_PORT+1 → up.sock → 本机的假上游。本机做不到断网命名空间时直接失败。
//
// 退出码：主流程（登录、建 key、发请求、请求记录里看到，带 token 和命中率；账号页加号、卡片 token、设置）全过为 0，否则 1。
// 逐页巡检的错误只打印，不影响退出码。
import { spawn, spawnSync } from "node:child_process"
import fs from "node:fs"
import http from "node:http"
import os from "node:os"
import path from "node:path"
import { fileURLToPath } from "node:url"

import { chromium } from "playwright-core"

import { relay } from "./relay.mjs"

const repo = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "../..")
const bin = process.env.ROSETTA_BIN ?? path.join(repo, "rosetta")
const port = Number(process.env.E2E_PORT ?? 18810)
const upPort = port + 1
const cdpPort = port + 2
if (port < 18800 || cdpPort > 18999) throw new Error("E2E_PORT 要让三个端口都在 18800-18999 里")
const rosettaEnv = { ...process.env, ROSETTA_TEST_LOOPBACK_ONLY: "1" }
const offline = path.join(repo, "scripts", "offline.sh") // 在断网的网络命名空间里跑命令
const browserPath = process.env.E2E_BROWSER ?? "/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe"
const dir = fs.mkdtempSync(path.join(os.tmpdir(), "rosetta-e2e-"))
const shots = process.env.E2E_SHOTS ?? path.join(dir, "shots")
fs.mkdirSync(shots, { recursive: true })

const adminName = "admin"
const adminPassword = "e2e-admin-password-0001" // 合成的
const upstreamKey = "sk-e2e-fake-upstream-key" // 合成的，只有假上游认
const limitedKey = "sk-e2e-limited-key" // 合成的：假上游让它拉清单，发对话回 403（测试连接“不通”用）
const base = `http://127.0.0.1:${port}`

const children = []
const log = (...a) => console.log("[e2e]", ...a)

// ───────────── 假上游：Anthropic Messages ─────────────

const upstreamHits = []
// 检查更新（v5-detail）：client_updates 指向这里，Claude Code 的“最新版”是 2.1.359（合成的，比照的 2.1.358 新）。
const fakeLatest = "2.1.359"
// 错误表（v5-detail）：下几条 POST /v1/messages 回这个状态码（测处理方式生效）；n 用完照常回。
const failNext = { status: 0, n: 0 }
const goodRefresh = "test-e2e-refresh-cc11" // 合成的
let refreshes = 0
function fakeUpstream() {
  const srv = http.createServer((req, res) => {
    let body = ""
    req.on("data", (c) => { body += c })
    req.on("end", () => {
      upstreamHits.push(`${req.method} ${req.url}`)
      if (req.method === "GET" && req.url.startsWith("/release/")) {
        res.writeHead(200, { "content-type": "application/json" })
        // 每个客户端各自的“最新版”（合成的）：Claude Code 比照的新，Codex 比照的新，agy 和照的一样
        const latest = { "/release/claude-code": fakeLatest, "/release/codex": "0.173.0", "/release/agy": "1.5.18" }[req.url] ?? ""
        res.end(JSON.stringify({ version: latest }))
        return
      }
      if (failNext.n > 0 && req.method === "POST" && req.url.split("?")[0].endsWith("/v1/messages")) {
        failNext.n--
        res.writeHead(failNext.status, { "content-type": "application/json" })
        res.end(JSON.stringify({ type: "error", error: { type: "api_error", message: `fake ${failNext.status}` } }))
        return
      }
      if (req.method === "POST" && req.url.split("?")[0].endsWith("/v1/oauth/token")) {
        // 刷新令牌（v2-refresh）：cc11 的 refresh token 能换（每次换一对新的，3 个半小时后过期）；别的回 invalid_grant。
        const r = JSON.parse(body || "{}")
        if (!String(r.refresh_token).startsWith(goodRefresh)) {
          res.writeHead(400, { "content-type": "application/json" })
          res.end(JSON.stringify({ error: "invalid_grant", error_description: "Refresh token not found or invalid" }))
          return
        }
        refreshes++
        res.writeHead(200, { "content-type": "application/json" })
        res.end(JSON.stringify({ token_type: "Bearer", access_token: `test-e2e-access-${refreshes}`, refresh_token: `${goodRefresh}-${refreshes}`, expires_in: 12600 }))
        return
      }
      if (req.headers["x-api-key"] === limitedKey && req.method === "POST") {
        res.writeHead(403, { "content-type": "application/json" })
        res.end(JSON.stringify({ type: "error", error: { type: "permission_error", message: "this key cannot use this model" } }))
        return
      }
      const oauthOK = String(req.headers.authorization ?? "").startsWith("Bearer test-e2e-access-") // 登录的号（cc11、cc12）
      if (req.headers["x-api-key"] !== upstreamKey && req.headers["x-api-key"] !== limitedKey && !oauthOK) {
        res.writeHead(401, { "content-type": "application/json" })
        res.end(JSON.stringify({ type: "error", error: { type: "authentication_error", message: "invalid x-api-key" } }))
        return
      }
      if (req.method === "POST" && req.url.split("?")[0].endsWith("/v1/messages")) {
        const r = JSON.parse(body || "{}")
        const msg = {
          id: "msg_e2e_1", type: "message", role: "assistant", model: r.model, content: [{ type: "text", text: "你好" }],
          stop_reason: "end_turn", stop_sequence: null,
          usage: { input_tokens: 12, cache_read_input_tokens: 88, cache_creation_input_tokens: 0, output_tokens: 3 },
        }
        if (r.stream) {
          res.writeHead(200, { "content-type": "text/event-stream" })
          const ev = (name, data) => res.write(`event: ${name}\ndata: ${JSON.stringify(data)}\n\n`)
          ev("message_start", { type: "message_start", message: { ...msg, content: [], stop_reason: null, usage: { input_tokens: 12, output_tokens: 0 } } })
          ev("content_block_start", { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } })
          ev("content_block_delta", { type: "content_block_delta", index: 0, delta: { type: "text_delta", text: "你好" } })
          ev("content_block_stop", { type: "content_block_stop", index: 0 })
          ev("message_delta", { type: "message_delta", delta: { stop_reason: "end_turn", stop_sequence: null }, usage: { output_tokens: 3 } })
          ev("message_stop", { type: "message_stop" })
          res.end()
          return
        }
        res.writeHead(200, { "content-type": "application/json", "request-id": "req_e2e_1" })
        res.end(JSON.stringify(msg))
        return
      }
      if (req.method === "GET" && req.url.split("?")[0].endsWith("/api/oauth/profile")) {
        // 订阅号的账号资料（取账号编号、认套餐）：Max 20x（合成的）
        res.writeHead(200, { "content-type": "application/json" })
        res.end(JSON.stringify({ account: { uuid: "00000000-0000-4000-8000-0000000000e2", has_claude_max: true },
          organization: { uuid: "org-e2e", organization_type: "claude_max", rate_limit_tier: "default_claude_max_20x" } }))
        return
      }
      if (req.method === "GET" && req.url.split("?")[0].endsWith("/api/oauth/usage")) {
        // 查额度（v3-credits）：两个窗口和一张还能用 4 次、3 天 14 个半小时后到期的重置卡（合成的）
        const in3d14h = new Date(Date.now() + ((3 * 24 + 14) * 60 + 30) * 60_000).toISOString()
        res.writeHead(200, { "content-type": "application/json" })
        res.end(JSON.stringify({ five_hour: { utilization: 12, resets_at: new Date(Date.now() + 2 * 3600_000).toISOString() },
          seven_day: { utilization: 55, resets_at: new Date(Date.now() + 5 * 86400_000).toISOString() },
          cedar_ember: { eligible: true, next_grant_id: "g_e2e", grants: [{ id: "g_e2e", resets_left: 4, ends_at: in3d14h, paused: false }] } }))
        return
      }
      if (req.method === "GET" && req.url.split("?")[0].endsWith("/v1/models")) {
        res.writeHead(200, { "content-type": "application/json" })
        res.end(JSON.stringify({ data: [{ type: "model", id: "claude-e2e-1", display_name: "Claude E2E", created_at: "2026-01-01T00:00:00Z" }], has_more: false, first_id: "claude-e2e-1", last_id: "claude-e2e-1" }))
        return
      }
      res.writeHead(404, { "content-type": "application/json" })
      res.end(JSON.stringify({ type: "error", error: { type: "not_found_error", message: "fake upstream: no such path" } }))
    })
  })
  return new Promise((resolve) => srv.listen(upPort, "127.0.0.1", () => resolve(srv)))
}

// ───────────── rosetta ─────────────

function cli(args, input = "") {
  const r = spawnSync(offline, [bin, ...args], { input, encoding: "utf8", env: rosettaEnv })
  if (r.status !== 0) throw new Error(`rosetta ${args.join(" ")} 失败：${r.stderr || r.stdout}`)
  return r.stdout
}

function writeConfig() {
  fs.writeFileSync(path.join(dir, "rosetta.yaml"), `# e2e 合成配置
listen: 127.0.0.1:${port}
database: data/rosetta.db
platforms:
  anthropic:
    base_url: http://127.0.0.1:${upPort}
    token_url: http://127.0.0.1:${upPort}/v1/oauth/token  # 刷新令牌也发给假上游（不写就是官方地址）
    models: ["claude-*"]
  # 导入的 OpenAI 登录号（合成令牌）的请求也只发给假上游
  openai:
    base_url: http://127.0.0.1:${upPort}/backend-api/codex
    token_url: http://127.0.0.1:${upPort}/oauth/token
  # google 没建号；地址也指向假上游，免得哪一步连到官方
  google:
    base_url: http://127.0.0.1:${upPort}
    token_url: http://127.0.0.1:${upPort}/token
limits: {first_byte_timeout: 5s, idle_timeout: 5s, max_retry_wait: 1s}
`)
  fs.writeFileSync(path.join(dir, "ak01.json"), JSON.stringify({ api_key: upstreamKey }))
  // 两个登录的号（合成令牌，3 个半小时后过期）：cc11 能刷新，cc12 的 refresh token 上游不认。
  const exp = new Date(Date.now() + 3.5 * 3600_000).toISOString()
  fs.writeFileSync(path.join(dir, "cc11.json"), JSON.stringify({ access_token: "test-e2e-access-cc11", refresh_token: goodRefresh, expires_at: exp }))
  fs.writeFileSync(path.join(dir, "cc12.json"), JSON.stringify({ access_token: "test-e2e-access-cc12", refresh_token: "test-e2e-refresh-cc12", expires_at: exp }))
  // anthropic 转换器加载时要这份资源（订阅号补的工具和提示）；api key 号用不到，放一份合成的（同 app/anthropic_test.go 的 syntheticExtras）。
  const res = path.join(dir, "resources/claude-code/2.1.358")
  fs.mkdirSync(res, { recursive: true })
  fs.writeFileSync(path.join(res, "subscriber-extras.json"), JSON.stringify({
    tools: { cli: [{ name: "Artifact", description: "synthetic", input_schema: { type: "object" } }] },
    user_email: "<system-reminder>email {email}</system-reminder>",
  }))
  // 写了 google 的插件设置，加载时要 agy 的提示原文；放一份合成的（同 testsupport/fakeag 的 Prompt）。
  const agy = path.join(dir, "resources/agy/1.5.18")
  fs.mkdirSync(agy, { recursive: true })
  fs.writeFileSync(path.join(agy, "prompt.json"), JSON.stringify({
    system: "synthetic agy system; workspace {{workspace}}; home {{home}}; conversation {{conversation_id}}",
    metadata: "The current local time is: {{time}}.", settings_change: "Model set to {{model}}.",
    system_message: "<SYSTEM_MESSAGE>restart at {{timestamp}}</SYSTEM_MESSAGE>", title: "synthetic title prompt",
    workspace: "/home/user/project", home: "/home/user",
  }))
}

/** 卡片“更多”菜单里的一项：先点卡片上的“更多”，再点菜单项。 */
async function cardMenu(id, item) {
  await page.locator(`[data-account="${id}"]`).getByRole("button", { name: `${id} 的更多操作` }).click()
  // 只在这张卡片的菜单里找：上一个菜单关的时候还在页面上（关闭动画），按名字找会找到两个。
  await page.getByRole("menu", { name: `${id} 的更多操作` }).getByRole("menuitem", { name: item, exact: true }).click()
}

async function waitFor(what, fn, ms = 15000) {
  const end = Date.now() + ms
  for (;;) {
    try {
      const v = await fn()
      if (v) return v
    } catch {
      // 还没好，接着等
    }
    if (Date.now() > end) throw new Error(`等 ${what} 超时`)
    await new Promise((r) => setTimeout(r, 200))
  }
}

/** 在断网的网络命名空间里起 rosetta serve，连同命名空间里那一半转发；本机这一半转发在这里起（见文件开头）。 */
async function startRosetta() {
  const inSock = path.join(dir, "in.sock"), upSock = path.join(dir, "up.sock")
  await relay(`tcp:${port}=>unix:${inSock}`)
  await relay(`unix:${upSock}=>tcp:${upPort}`)
  const out = fs.openSync(path.join(dir, "rosetta.log"), "a")
  const relayJS = path.join(path.dirname(fileURLToPath(import.meta.url)), "relay.mjs")
  const p = spawn(offline, ["bash", "-c", `"${process.execPath}" "$0" "unix:$1=>tcp:$2" "tcp:$3=>unix:$4" & exec "$5" serve "$6"`,
    relayJS, inSock, String(port), String(upPort), upSock, bin, dir], { stdio: ["ignore", out, out], env: rosettaEnv, detached: true })
  // 命名空间里的转发和 rosetta 是同一个进程组：结束时整组一起停。
  children.push({ kill: (sig) => { try { process.kill(-p.pid, sig) } catch { /* 已经退出 */ } } })
  return waitFor("rosetta 起来", async () => (await fetch(`${base}/api/setup`)).ok)
}

// ───────────── 浏览器 ─────────────

let browser = null
let winProfile = "" // WSL 里起 Windows 浏览器时它的用户目录（WSL 的路径），结束时删掉

async function openBrowser() {
  if (!fs.existsSync(browserPath)) throw new Error(`找不到浏览器 ${browserPath}；用环境变量 E2E_BROWSER 给 Chrome、Chromium 或 Edge 的路径`)
  if (!browserPath.endsWith(".exe")) return chromium.launch({ executablePath: browserPath, headless: true })
  // WSL 里的 Windows 浏览器：Windows 程序读不了 Linux 路径，用户目录放在 Windows 的临时目录。
  const winTemp = spawnSync("cmd.exe", ["/c", "echo %TEMP%"], { encoding: "utf8", cwd: "/mnt/c" }).stdout.trim()
  const profile = `${winTemp}\\rosetta-e2e-${port}`
  winProfile = spawnSync("wslpath", ["-u", profile], { encoding: "utf8" }).stdout.trim()
  const p = spawn(browserPath, [`--headless=new`, `--remote-debugging-port=${cdpPort}`, `--user-data-dir=${profile}`,
    "--no-first-run", "--no-default-browser-check", "--disable-extensions", "--window-size=1440,900", "about:blank"], { cwd: "/mnt/c", stdio: "ignore" })
  children.push(p)
  await waitFor("浏览器调试口", async () => (await fetch(`http://127.0.0.1:${cdpPort}/json/version`)).ok, 30000)
  return chromium.connectOverCDP(`http://127.0.0.1:${cdpPort}`)
}

// ───────────── 主流程 ─────────────

const problems = [] // 逐页巡检看到的错误：{ page, kind, text }
let page = null // 失败时截一张图

async function main() {
  log("临时目录", dir)
  const probe = spawnSync(offline, ["true"], { encoding: "utf8" })
  if (probe.status !== 0) throw new Error(`断网的网络命名空间起不来：${probe.stderr}`)
  writeConfig()
  const up = await fakeUpstream()
  cli(["account", "add", dir, "ak01", "--platform", "anthropic", "--credentials", path.join(dir, "ak01.json")])
  for (const id of ["cc11", "cc12"]) {
    cli(["account", "add", dir, id, "--platform", "anthropic", "--credentials", path.join(dir, `${id}.json`)])
    cli(["account", "set", dir, id, "--enabled", "false"]) // 暂停，对话不挑它们
  }
  // DeepSeek 的号（v5-deepseek；地址指向假上游，DeepSeek 插件的默认地址是官方的）：截它的设置对话框
  cli(["account", "add", dir, "ds01", "--platform", "deepseek", "--format", "claude", "--base-url", `http://127.0.0.1:${upPort}`, "--credentials", path.join(dir, "ak01.json")])
  // 再加一个 chat 格式的 DeepSeek 号；暂停，对话不挑它。
  cli(["account", "add", dir, "ds03", "--platform", "deepseek", "--format", "chat", "--base-url", `http://127.0.0.1:${upPort}/v1`,
    "--credentials", path.join(dir, "ak01.json")])
  cli(["account", "set", dir, "ds03", "--enabled", "false"])
  await startRosetta()
  log("rosetta 起来了", base)
  browser = await openBrowser()
  const ctx = browser.contexts()[0] ?? await browser.newContext()
  page = await ctx.newPage()
  await page.setViewportSize({ width: 1440, height: 900 })
  let current = "login"
  // 不记的控制台错误：不是网页自己的脚本打的（浏览器扩展）；接口回 4xx、5xx 时浏览器自己打的 Failed to load resource
  // （已经记在“接口”里）；Windows 的 Edge 自己注入的脚本报的 unload 权限（网页的代码里没有 unload，11-25 查过构建产物）。
  const browserNoise = ["Failed to load resource", "Permissions policy violation: unload"]
  page.on("console", (m) => {
    if (m.type() !== "error" || browserNoise.some((n) => m.text().startsWith(n)) || !m.location().url.startsWith(base)) return
    problems.push({ page: current, kind: "控制台", text: m.text() })
  })
  page.on("pageerror", (e) => {
    if (e.stack?.includes("chrome-extension://")) return // 浏览器扩展的异常，不是网页的
    problems.push({ page: current, kind: "脚本异常", text: e.stack || String(e) })
  })
  page.on("response", (r) => {
    const u = new URL(r.url())
    if (u.pathname.startsWith("/api/") && r.status() >= 400 && u.pathname !== "/api/whoami") {
      problems.push({ page: current, kind: "接口", text: `${r.request().method()} ${u.pathname}${u.search} → ${r.status()}` })
    }
  })
  const shot = (name) => page.screenshot({ path: path.join(shots, `${name}.png`), fullPage: true })

  // 1. 还没有管理员：登录页说明怎么用命令建；用命令建好（rosetta 不用重启），刷新后出现登录框
  await page.goto(`${base}/`)
  await page.getByText("尚未创建管理员").waitFor({ timeout: 10000 })
  await shot("00-no-admin")
  cli(["user", "add", dir, adminName, "--admin"], `${adminPassword}\n`)
  await page.reload()
  log("没有管理员时的说明页对，用命令建好管理员")

  // 2. 登录
  await page.getByLabel("用户名").fill(adminName)
  await page.getByLabel("密码", { exact: true }).fill(adminPassword)
  await shot("01-login")
  await page.getByRole("button", { name: "登录" }).click()
  await page.waitForURL(/\/dashboard/)
  current = "dashboard"
  await page.waitForLoadState("networkidle").catch(() => undefined)
  log("登录成功，到了", new URL(page.url()).pathname)

  // 3. 建 key
  current = "keys"
  await page.goto(`${base}/keys`)
  await page.getByRole("button", { name: "创建密钥" }).click()
  const dialog = page.getByRole("dialog")
  await dialog.getByLabel("名称").fill("e2e-key")
  await page.screenshot({ path: path.join(shots, "v3keys-create-auto.png") })
  await dialog.getByRole("button", { name: "创建", exact: true }).click()
  const secret = await dialog.getByLabel("新密钥").inputValue({ timeout: 10000 })
  if (!secret) throw new Error("弹窗里没有新 key 的原文")
  await shot("02-key-created")
  log("建好 key（原文不打印）")
  // 3b. 创建成功的对话框里有使用说明（v3-keys）：服务地址默认是浏览器当前的地址，三个客户端标签都填好了原文。
  const usage = async (want) => {
    const text = await dialog.innerText()
    if (!text.includes(want)) throw new Error("使用说明里没填对密钥")
  }
  if (await dialog.getByLabel("服务地址").inputValue() !== base) throw new Error("服务地址默认不是浏览器当前的地址")
  await usage(`ANTHROPIC_BASE_URL="${base}"`)
  await usage(`"ANTHROPIC_AUTH_TOKEN": "${secret}"`)
  await page.waitForTimeout(300)
  await page.screenshot({ path: path.join(shots, "v3keys-usage-claude.png") })
  await dialog.getByRole("button", { name: "Codex", exact: true }).click()
  await usage(`base_url = "${base}"`) // 根地址：Codex 客户端插件 /responses、/v1/responses 都接

  await usage(`GATEWAY_API_KEY="${secret}"`)
  await page.waitForTimeout(300) // 标签的底色有动画
  await page.screenshot({ path: path.join(shots, "v3keys-usage-codex.png") })
  await dialog.getByRole("button", { name: "Antigravity CLI", exact: true }).click() // 具体客户端，chat 协议
  await usage(`Authorization: Bearer ${secret}`)
  await page.waitForTimeout(300) // 标签的底色有动画
  await page.screenshot({ path: path.join(shots, "v3keys-usage-openai.png") })
  await dialog.getByRole("button", { name: "完成" }).click()
  // 3c. 自己输入密钥：太短时提示、不能创建；写对了能建、能用；同一个密钥再建一次回“API 密钥已存在”。
  const ownKey = "e2e-custom-key_000000000001" // 合成的
  await page.getByRole("button", { name: "创建密钥" }).click()
  await dialog.getByLabel("名称").fill("e2e-own")
  await dialog.getByRole("button", { name: "自定义", exact: true }).click()
  await dialog.getByLabel("自定义密钥").fill("short-key")
  await dialog.getByText("至少 16 个字符", { exact: true }).waitFor({ timeout: 5000 })
  if (await dialog.getByRole("button", { name: "创建", exact: true }).isEnabled()) throw new Error("自定义密钥太短时还能创建")
  await dialog.getByLabel("自定义密钥").fill(ownKey)
  await page.waitForTimeout(300) // 标签的底色有动画
  await page.screenshot({ path: path.join(shots, "v3keys-create-custom.png") })
  await dialog.getByRole("button", { name: "创建", exact: true }).click()
  if (await dialog.getByLabel("新密钥").inputValue({ timeout: 10000 }) !== ownKey) throw new Error("创建成功后显示的不是自己输入的密钥")
  await usage(`"ANTHROPIC_AUTH_TOKEN": "${ownKey}"`)
  await dialog.getByRole("button", { name: "完成" }).click()
  if ((await fetch(`${base}/status`, { headers: { "x-api-key": ownKey } })).status !== 200) throw new Error("自己输入的密钥不能用")
  await page.getByRole("button", { name: "创建密钥" }).click()
  await dialog.getByLabel("名称").fill("e2e-own2")
  await dialog.getByRole("button", { name: "自定义", exact: true }).click()
  await dialog.getByLabel("自定义密钥").fill(ownKey)
  await dialog.getByRole("button", { name: "创建", exact: true }).click()
  await dialog.getByText(/API 密钥已存在/).waitFor({ timeout: 10000 })
  await page.waitForTimeout(300) // 标签的底色有动画
  await page.screenshot({ path: path.join(shots, "v3keys-create-custom-dup.png") })
  await dialog.getByRole("button", { name: "取消", exact: true }).click()
  // 3d. 列表每行的“使用密钥”：原文拿不回来，填占位。
  await page.getByRole("button", { name: "密钥 e2e-own 的操作" }).click()
  await page.getByRole("menuitem", { name: "使用密钥" }).click()
  await usage(`"ANTHROPIC_AUTH_TOKEN": "<你的 API 密钥>"`)
  if ((await dialog.innerText()).includes(ownKey)) throw new Error("列表的使用说明里不该有密钥原文")
  await page.waitForTimeout(300)
  await page.screenshot({ path: path.join(shots, "v3keys-usage-list.png") })
  await page.keyboard.press("Escape")
  log("密钥：创建成功后有使用说明（3 个客户端）；自己输入的能建、能用，太短、重复都拦下；列表的“使用密钥”填占位")

  // 4. 用 key 发一条请求
  const ask = async () => {
    const res = await fetch(`${base}/v1/messages`, {
      method: "POST",
      headers: { "content-type": "application/json", "x-api-key": secret, "anthropic-version": "2023-06-01" },
      body: JSON.stringify({ model: "claude-e2e-1", max_tokens: 16, messages: [{ role: "user", content: "你好" }] }),
    })
    const reply = await res.text()
    if (res.status !== 200 || !reply.includes("你好")) throw new Error(`/v1/messages 回 ${res.status}：${reply.slice(0, 300)}`)
  }
  await ask()
  log("/v1/messages 回 200，假上游收到", upstreamHits.filter((h) => h.includes("/v1/messages")).length, "条")

  // 5. 请求记录里看到这一条
  current = "requests"
  await page.goto(`${base}/requests`)
  await waitFor("请求记录里出现这一条", async () => {
    // token 列：合计 103、缓存命中率 88 ÷（12 + 88 + 0）= 88.0%（同格式直通时从整包回复的 usage 读）
    const row = page.getByRole("row").filter({ hasText: "e2e-key" }).filter({ hasText: "claude-e2e-1" }).filter({ hasText: "88.0%" })
    if (await row.count() > 0) return true
    await page.reload()
    return false
  }, 20000)
  await shot("03-requests")
  log("请求记录里看到了这一条（带 token 和命中率）")

  // 5b. 账号页：加号对话框 5 步（插件 claude、填 API key），新号 ak02（ak01 已暂停，请求会走 ak02）
  current = "accounts·加号"
  await page.goto(`${base}/accounts`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  await page.getByRole("button", { name: "添加账号", exact: true }).click()
  const add = page.getByRole("dialog")
  const claudeCard = add.getByRole("listitem").filter({ hasText: /^Anthropic/ }).first()
  await claudeCard.waitFor({ timeout: 10000 })
  await shot("s4-add-1-plugin")
  await claudeCard.click()
  await add.getByRole("button", { name: /^API Key/ }).waitFor()
  await shot("s4-add-2-auth")
  await add.getByRole("button", { name: /^API Key/ }).click()
  await add.getByLabel("名称").fill("ak01")
  await add.getByRole("button", { name: "下一步" }).click() // 点下一步才查重、查设置（输入时不调接口）
  await add.getByText("名称 ak01 已存在").waitFor({ timeout: 10000 })
  await add.getByLabel("名称").fill("ak02")
  await add.getByLabel("备注").fill("e2e 第二个号")
  await add.getByRole("button", { name: /更多设置/ }).click()
  await add.getByLabel("代理").fill("127.0.0.1:1080")
  await add.getByRole("button", { name: "下一步" }).click()
  await add.getByText("格式错误").first().waitFor({ timeout: 10000 }) // 代理写法点了下一步才查
  await add.getByLabel("代理").fill("")
  await shot("s4-add-3-basic")
  await add.getByRole("button", { name: "下一步" }).click()
  await add.getByLabel("API key").fill(upstreamKey)
  await shot("s4-add-4-key")
  await add.getByRole("button", { name: "添加", exact: true }).click()
  await add.getByText(/\d+ 个模型/).waitFor({ timeout: 15000 }) // 结果页自动拉清单
  await shot("s4-add-5-result")
  if (!(await add.getByText("已添加", { exact: true }).isVisible())) throw new Error("结果页没写“已添加”")
  await add.getByRole("button", { name: "查看账号", exact: true }).click()
  log("加号对话框 5 步加了 ak02（API key），结果页拉到了清单")

  // 5d. 发一条请求，ak02 的卡片上今天的 token 从 0 变成 103（12 + 88 + 0 + 3）。
  //     没有账号优先级了：请求前暂停 ak01，确保这一条落在 ak02，测完再启用 ak01。
  cli(["account", "set", dir, "ak01", "--enabled", "false"])
  const card = page.locator('[data-account="ak02"]')
  const todayTokens = card.locator('[data-slot="today-stats"] [data-slot="stat"]', { hasText: "今日 Token" })
  await todayTokens.filter({ hasText: /^今日 Token\s*0$/ }).waitFor({ timeout: 10000 })
  await ask()
  await waitFor("ak02 卡片上的 token 变成 103", async () => {
    await page.reload()
    await page.waitForLoadState("networkidle").catch(() => undefined)
    return /^今日 Token\s*103$/.test((await todayTokens.innerText()).trim())
  }, 20000)
  cli(["account", "set", dir, "ak01", "--enabled", "true"])
  await shot("s4-card-tokens")
  log("ak02 的卡片：今天 0 token → 103 token")

  // 5e. 设置对话框：改备注，保存前看到改动，确认后存好
  current = "accounts·设置"
  await card.getByRole("button", { name: "编辑" }).click()
  const set = page.getByRole("dialog")
  await set.getByLabel("备注").fill("e2e 改过的备注")
  await shot("s4-settings")
  await shot("v4-account-advanced")
  await set.getByRole("button", { name: "保存", exact: true }).click()
  await set.getByText("将修改 1 项").waitFor({ timeout: 10000 })
  await shot("s4-settings-diff")
  await set.getByRole("button", { name: "确认", exact: true }).click()
  await page.getByText("已保存", { exact: true }).waitFor({ timeout: 10000 })
  await page.keyboard.press("Escape")
  await card.getByText("e2e 改过的备注").waitFor({ timeout: 10000 })
  log("设置对话框：改备注，看到改动、确认后存好")

  // 5f. 登录加号走到第 4 步：只生成登录地址（POST /oauth/start，不连上游）
  current = "accounts·登录"
  await page.getByRole("button", { name: "添加账号", exact: true }).click()
  await add.getByRole("listitem").filter({ hasText: /^Anthropic/ }).first().click()
  await add.getByRole("button", { name: /^浏览器授权/ }).click()
  await add.getByRole("button", { name: "下一步" }).click()
  await add.getByText("请填写名称").waitFor({ timeout: 5000 })
  await add.getByLabel("名称").fill("cc01")
  await add.getByRole("button", { name: "下一步" }).click()
  await add.getByText(/等待授权/).waitFor({ timeout: 10000 })
  await shot("s4-add-4-login")
  await page.keyboard.press("Escape")
  log("登录加号走到第 4 步，生成了登录地址")

  // 5g. 测试连接：ak01 通（绿）；ak09（假上游回 403）不通（红，冷却 30 分钟）；勾 3 个号批量测，逐个出结果；请求记录里标成测试。
  current = "accounts·测试"
  fs.writeFileSync(path.join(dir, "ak09.json"), JSON.stringify({ api_key: limitedKey }))
  cli(["account", "add", dir, "ak09", "--platform", "anthropic", "--credentials", path.join(dir, "ak09.json")])
  await waitFor("ak09 拉到清单", async () => (await (await page.request.post(`${base}/api/accounts/ak09/sync`)).json()).models?.length > 0, 15000)
  await page.goto(`${base}/accounts`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  const testDialog = page.getByRole("dialog")
  await cardMenu("ak01", "测试连接")
  await testDialog.getByRole("button", { name: "测试连接", exact: true }).click()
  await testDialog.getByText("你好", { exact: true }).waitFor({ timeout: 15000 })
  if (!(await testDialog.getByText("测试通过", { exact: true }).isVisible())) throw new Error("测试 ak01 没写“测试通过”")
  await page.waitForTimeout(300)
  await page.screenshot({ path: path.join(shots, "test-ok.png") })
  await page.keyboard.press("Escape")
  await cardMenu("ak09", "测试连接")
  await testDialog.getByRole("button", { name: "测试连接", exact: true }).click()
  await testDialog.getByText(/冷却中/).waitFor({ timeout: 15000 })
  // 错误归成一句短话（403 → 没有权限），原文点“详情”展开
  await testDialog.getByRole("button", { name: "详情", exact: true }).click()
  if (!(await testDialog.getByText("测试失败", { exact: true }).isVisible()) || !(await testDialog.getByText("测试失败：没有权限", { exact: true }).isVisible()) ||
    !(await testDialog.getByText(/this key cannot use this model/).isVisible())) {
    throw new Error("测试 ak09 没写“测试失败：没有权限”和展开的错误原文")
  }
  await page.waitForTimeout(300)
  await page.screenshot({ path: path.join(shots, "test-fail.png") })
  await page.keyboard.press("Escape")
  for (const id of ["ak01", "ak02", "ak09"]) await page.getByRole("checkbox", { name: `选择 ${id}` }).click()
  await page.locator('[data-slot="batch-bar"]').getByRole("button", { name: "测试连接", exact: true }).click()
  await testDialog.getByRole("button", { name: "测试连接", exact: true }).click()
  await waitFor("批量测完", async () => (await testDialog.getByText("测试通过", { exact: true }).count()) === 2 && (await testDialog.getByText("测试失败", { exact: true }).count()) === 1, 20000)
  await page.waitForTimeout(300)
  await page.screenshot({ path: path.join(shots, "test-batch.png") })
  await page.keyboard.press("Escape")
  await page.locator('[data-slot="batch-bar"]').getByRole("button", { name: "取消选择" }).click()
  await page.goto(`${base}/requests`)
  await page.getByRole("row").filter({ hasText: "测试" }).filter({ hasText: "ak09" }).first().waitFor({ timeout: 10000 })
  await shot("test-requests")
  log("测试连接：ak01 通，ak09 不通（冷却），批量 3 个逐个出结果，请求记录里标成测试")

  // 5h. 批量导入：选一个 CPA 认证目录的 zip 和一个 rosetta 凭据、贴一段 sub2api 导出 → 预览表（不写库）→ 改一个名字
  //     → 导入 → 结果表。令牌都是合成的；导入的号的地址、换令牌地址都指向假上游（见 writeConfig）。
  current = "accounts·导入"
  await page.goto(`${base}/accounts`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  const far = "2099-01-01T00:00:00Z"
  const cpaDir = path.join(dir, "cpa-auths")
  fs.mkdirSync(cpaDir, { recursive: true })
  fs.writeFileSync(path.join(cpaDir, "claude-e2e@example.invalid.json"), JSON.stringify({ type: "claude", access_token: "e2e-access-c", refresh_token: "e2e-refresh-c",
    email: "e2e@example.invalid", expired: far, proxy_url: "socks5://127.0.0.1:1080", priority: 2, prefix: "team", note: "CPA 来的" }))
  fs.writeFileSync(path.join(cpaDir, "codex-e2e.json"), JSON.stringify({ type: "codex", access_token: "e2e-access-x", refresh_token: "e2e-refresh-x",
    email: "e2e-x@example.invalid", expired: far, account_id: "acct-e2e" }))
  fs.writeFileSync(path.join(cpaDir, "gemini-e2e.json"), JSON.stringify({ type: "gemini", token: { access_token: "e2e-access-g" } }))
  fs.writeFileSync(path.join(cpaDir, "readme.txt"), "not an auth file")
  const zipPath = path.join(dir, "cpa-auths.zip")
  const zr = spawnSync("python3", ["-I", "-c", "import sys, zipfile, os\nwith zipfile.ZipFile(sys.argv[1], 'w') as z:\n  for n in sorted(os.listdir(sys.argv[2])): z.write(os.path.join(sys.argv[2], n), 'auths/' + n)", zipPath, cpaDir])
  if (zr.status !== 0) throw new Error(`打 zip 失败：${zr.stderr}`)
  const sub2api = { type: "sub2api-data", version: 1, exported_at: "2026-11-26T10:00:00+08:00", proxies: [], accounts: [
    { name: "claude 同一个号", platform: "anthropic", type: "oauth", credentials: { access_token: "e2e-access-c2", refresh_token: "e2e-refresh-c2", expires_at: "4070908800" }, extra: { email_address: "e2e@example.invalid" } },
    { name: "deepseek", notes: "sub2api 来的", platform: "deepseek", type: "apikey", priority: 3, rate_multiplier: 1.5,
      credentials: { api_key: "e2e-key-d", base_url: `http://127.0.0.1:${upPort}`, model_mapping: { "claude-e2e-1": "deepseek-chat" } } },
    { name: "st", platform: "anthropic", type: "setup-token", credentials: { access_token: "e2e-access-s" } },
  ] }
  await page.getByRole("button", { name: "添加账号", exact: true }).click()
  await add.getByRole("listitem").filter({ hasText: /^OpenAI/ }).first().click()
  await add.getByRole("button", { name: /^导入/ }).click()
  await add.locator('input[aria-label="凭证文件"]').setInputFiles([
    { name: "cpa-auths.zip", mimeType: "application/zip", buffer: fs.readFileSync(zipPath) },
    { name: "mine.json", mimeType: "application/json", buffer: Buffer.from(JSON.stringify({ access_token: "e2e-access-r", refresh_token: "e2e-refresh-r", email: "e2e-r@example.invalid" })) },
  ])
  await add.getByRole("button", { name: "粘贴 JSON" }).click()
  await add.getByLabel("粘贴的 JSON").fill(JSON.stringify(sub2api, null, 2))
  await add.getByRole("button", { name: "添加", exact: true }).click()
  const previewTable = add.getByRole("table", { name: "导入预览" })
  await waitFor("预览表 8 行", async () => (await previewTable.locator("tbody tr").count()) === 8)
  await add.getByLabel("mine.json 的名称").fill("cx-e2e")
  await add.getByLabel("mine.json 的名称").press("Enter") // 名称失焦/回车才重新预览
  await add.getByText("新增 4 · 更新 0 · 跳过 2 · 失败 2").waitFor({ timeout: 10000 })
  await waitFor("改的名字预览过", async () => !(await add.getByRole("status").locator('[data-slot="spinner"], svg.animate-spin').count()))
  const ids = () => page.evaluate(async () => (await (await fetch("/api/accounts")).json()).accounts.map((a) => a.id))
  const before = await ids()
  if (before.includes("cx-e2e") || before.includes("deepseek")) throw new Error("预览写了库")
  await shot("v2-import-preview")
  await add.getByRole("button", { name: "导入 4 个" }).click()
  await add.getByRole("table", { name: "导入结果" }).waitFor({ timeout: 10000 })
  await add.getByText("已导入：新增 4 · 更新 0 · 跳过 2 · 失败 2").waitFor({ timeout: 10000 })
  await shot("v2-import-result")
  await page.keyboard.press("Escape")
  for (const id of ["claude-e2e-example.invalid", "codex-e2e", "cx-e2e", "deepseek"]) {
    await page.locator(`[data-account="${id}"]`).waitFor({ timeout: 10000 })
  }
  log("批量导入：预览 8 行（新增 4、跳过 2、失败 2）不写库，改名后导入，账号页看到 4 个新号；号数", before.length, "→", (await ids()).length)

  // 6. 逐页巡检：侧边栏的每一页
  const links = await page.locator('[data-sidebar="menu-button"][href^="/"]').evaluateAll((els) => els.map((e) => e.getAttribute("href")))
  for (const href of [...new Set(links)]) {
    current = href.replace("/", "")
    await page.goto(base + href)
    await page.waitForLoadState("networkidle").catch(() => undefined)
    await page.waitForTimeout(800)
    const alerts = await page.locator('main [role="alert"], main [data-slot="alert"], main .text-destructive').allInnerTexts()
    for (const a of alerts.map((t) => t.replace(/\s+/g, " ").trim()).filter(Boolean)) problems.push({ page: current, kind: "页面", text: a })
    await shot(`page-${current}`)
  }

  // 7. 点开弹窗和不改业务数据的按钮：依次点、看一眼、关掉。只记错误，不判对错。
  //    “登录加号 → 开始”只让 rosetta 生成登录地址（POST /oauth/start），不连上游。
  const dialogs = page.getByRole("dialog")
  const clicks = [
    ["accounts", "模型清单", [page.locator('[data-slot="models-line"] button').first()]],
    ["accounts", "编辑", [page.getByRole("button", { name: "编辑" }).first()]],
    ["accounts", "添加账号", [page.getByRole("button", { name: "添加账号", exact: true }), dialogs.getByRole("listitem").first()]],
    ["requests", "看一条记录", [page.getByRole("row").filter({ hasText: "e2e-key" }).first()]],
    ["users", "创建用户", [page.getByRole("button", { name: "创建用户" })]],
    // 每个对话框都截一张（只打开、看、关掉，不改数据）。
    ["accounts", "编辑-模型", [page.getByRole("button", { name: "编辑" }).first(), dialogs.getByRole("tab", { name: "模型" })]],
    ["accounts", "编辑-凭证", [page.getByRole("button", { name: "编辑" }).first(), dialogs.getByRole("tab", { name: "凭证" })]],
    ["accounts", "编辑-错误处理", [page.getByRole("button", { name: "编辑" }).first(), dialogs.getByRole("navigation", { name: "目录" }).getByRole("button", { name: "错误处理" })]],
    ["accounts", "删除确认", [page.getByRole("button", { name: /的更多操作$/ }).first(), page.getByRole("menuitem", { name: "删除" })]],
    ["accounts", "更多菜单", [page.getByRole("button", { name: /的更多操作$/ }).first()]],
    ["accounts", "导入", [page.getByRole("button", { name: "添加账号", exact: true }), dialogs.getByRole("listitem").filter({ hasText: /^OpenAI/ }).first(), dialogs.getByRole("button", { name: /^导入/ })]],
    ["accounts", "DeepSeek", [page.getByRole("button", { name: "添加账号", exact: true }), dialogs.locator('[data-card="deepseek"]'),
      dialogs.getByRole("button", { name: /^API Key/ })]],
    ["accounts", "批量修改代理", [page.getByRole("checkbox", { name: /^选择 / }).first(), page.getByRole("button", { name: "修改代理" })]],
    ["accounts", "列表布局", [page.getByRole("button", { name: "列表", exact: true })]],
    ["accounts", "卡片布局", [page.getByRole("button", { name: "卡片", exact: true })]],
    ["keys", "创建密钥", [page.getByRole("button", { name: "创建密钥" })]],
    ["keys", "分配用户", [page.getByRole("button", { name: /的操作$/ }).first(), page.getByRole("menuitem", { name: "分配用户" })]],
    ["keys", "删除确认", [page.getByRole("button", { name: /的操作$/ }).first(), page.getByRole("menuitem", { name: "删除" })]],
    ["users", "编辑", [page.getByRole("button", { name: /的操作$/ }).first(), page.getByRole("menuitem", { name: "编辑" })]],
    ["users", "修改密码", [page.getByRole("button", { name: /的操作$/ }).first(), page.getByRole("menuitem", { name: "修改密码" })]],
    ["users", "删除确认", [page.getByRole("button", { name: /的操作$/ }).first(), page.getByRole("menuitem", { name: "删除" })]],
    ["routing", "新建规则", [page.getByRole("button", { name: "新建规则" }).first()]],
    ["settings", "平台设置", [page.locator('[data-type-item="google"]')]],
    ["dashboard", "我的密码", [page.locator('[data-sidebar="footer"] [data-sidebar="menu-button"]'), page.getByRole("menuitem", { name: "修改密码" })]],
  ]
  for (const [where, name, steps] of clicks) {
    current = `${where}·${name}`
    if (new URL(page.url()).pathname !== `/${where}`) {
      await page.goto(`${base}/${where}`)
      await page.waitForLoadState("networkidle").catch(() => undefined)
    }
    try {
      for (const target of steps) {
        await target.click({ timeout: 5000 })
        await page.waitForTimeout(500)
      }
    } catch {
      problems.push({ page: current, kind: "页面", text: "找不到要点的按钮或行" })
    }
    await page.waitForTimeout(1000)
    const texts = await page.locator('[role="dialog"] .text-destructive, [role="dialog"] [data-slot="alert"], [data-sonner-toast][data-type="error"]').allInnerTexts()
    for (const t of texts.map((x) => x.replace(/\s+/g, " ").trim()).filter(Boolean)) problems.push({ page: current, kind: "页面", text: t })
    await shot(`click-${where}-${name}`)
    await page.keyboard.press("Escape")
    await page.waitForTimeout(300)
  }

  // 8v3. 平台（v5-deepseek）：添加账号第 1 步列平台目录里的全部 8 个平台（框架预置），一个平台一张卡片；没有插件适用的
  //      （Kimi、智谱、MiniMax、OpenRouter）灰色、写“暂无插件”、点了不动。DeepSeek 只有一个插件，点了直接到添加方式；
  //      地址框的占位是插件这个格式的默认地址（chat → https://api.deepseek.com，claude → https://api.deepseek.com/anthropic），
  //      地址留空也能下一步。不真的加号（默认地址是真上游）。账号页浅色、深色各一张，插件列表一张。
  current = "accounts·平台"
  await page.goto(`${base}/accounts`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  await page.getByRole("button", { name: "添加账号", exact: true }).click()
  const pAdd = page.getByRole("dialog")
  const dsCard = pAdd.locator('[data-card="deepseek"]')
  await dsCard.waitFor({ timeout: 10000 })
  if (await pAdd.locator('img[data-platform="anthropic"]').count() !== 1) throw new Error("第 1 步 Anthropic 卡片没有平台图标")
  const cardTitles = (await pAdd.getByRole("list", { name: "平台" }).getByRole("listitem").locator(":scope > span.font-medium").allInnerTexts()).map((t) => t.trim())
  if (cardTitles.join(",") !== "Anthropic,OpenAI,Google,DeepSeek,MiniMax,Z.ai,Moonshot,阿里云") throw new Error(`第 1 步的卡片：${cardTitles.join(",")}`)
  if ((await pAdd.innerText()).includes("插件")) throw new Error("添加账号第 1 步出现了插件")
  await shot("v5-add-1-platform-light")
  await page.emulateMedia({ colorScheme: "dark" })
  await page.waitForTimeout(500)
  await shot("v5-add-1-platform-dark")
  await page.emulateMedia({ colorScheme: "light" })
  await dsCard.click()
  await pAdd.getByRole("combobox", { name: "接口格式" }).click()
  await page.getByRole("option", { name: "Messages", exact: true }).click()
  await pAdd.getByRole("button", { name: /^API Key/ }).click()
  await pAdd.getByRole("button", { name: /更多设置/ }).click()
  const baseBox = pAdd.getByLabel("地址")
  const wantPlaceholder = async (want) => waitFor(`地址占位是 ${want}`, async () => (await baseBox.getAttribute("placeholder")) === want, 5000)
  await wantPlaceholder("https://api.deepseek.com/anthropic")
  await pAdd.getByLabel("名称").fill("ds02")
  await waitFor("DeepSeek 地址留空能下一步", async () => pAdd.getByRole("button", { name: "下一步" }).isEnabled(), 10000)
  await shot("v5-add-3-basic-deepseek")
  await page.keyboard.press("Escape")
  log("加号：8 个平台；DeepSeek 的地址占位是平台按格式的默认地址")
  await page.goto(`${base}/accounts`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  // 卡片的标签是“平台图标 + 平台名”（v3-pluginid）：名称前面不再单放图标；卡片上不出现插件名称。
  for (const [id, pf, title] of [["ds01", "deepseek", "DeepSeek"], ["ds03", "deepseek", "DeepSeek"], ["ak01", "anthropic", "Anthropic"]]) {
    const card = page.locator(`[data-account="${id}"]`)
    await card.locator(`[data-platform-tag="${pf}"] img[data-platform="${pf}"]`).first().waitFor({ timeout: 10000 })
    if ((await card.locator(`[data-platform-tag="${pf}"]`).innerText()).trim() !== title) throw new Error(`${id} 的标签不是 ${title}`)
    if (await card.locator('img[data-platform]').count() !== 1) throw new Error(`${id} 的卡片上平台图标不止一个`)
    if (id !== "ak01" && (await card.locator(`[data-platform-tag]`).count()) !== 1) throw new Error(`${id} 的卡片上标签不对`)
  }
  // 标签栏按平台分（只列有账号的平台），圆点是平台的颜色。
  const tabNames = (await page.getByRole("tab").allInnerTexts()).map((t) => t.replace(/\s*\d+$/, "").trim())
  for (const want of ["全部", "Anthropic", "DeepSeek"]) if (!tabNames.includes(want)) throw new Error(`标签栏没有 ${want}：${tabNames.join(",")}`)
  if (tabNames.includes("Kimi") || tabNames.includes("Google")) throw new Error(`标签栏只列有账号的平台：${tabNames.join(",")}`)
  await page.waitForTimeout(300)
  await shot("v3-accounts-light")
  await shot("pluginid-accounts-light")
  await page.emulateMedia({ colorScheme: "dark" })
  await page.waitForTimeout(500)
  await shot("v3-accounts-dark")
  await shot("pluginid-accounts-dark")
  await page.emulateMedia({ colorScheme: "light" })
  await page.getByRole("button", { name: "列表", exact: true }).click()
  await page.locator('[data-platform-tag="deepseek"]').first().waitFor({ timeout: 10000 })
  await page.waitForTimeout(300)
  await shot("pluginid-accounts-list")
  await page.getByRole("button", { name: "卡片", exact: true }).click()
  // 8z. 仪表盘、请求记录按平台（v3-pluginid）：可用性每行“平台图标 + 平台名”（每行都有图标，左边对齐）；分布按平台；
  //     请求记录的账号列是平台标签 + 号名。浅色、深色各一张。
  current = "dashboard·平台"
  await page.goto(`${base}/dashboard`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  const avail = page.locator('[data-slot="card"]').filter({ has: page.getByText("可用性", { exact: true }) }).first()
  await avail.locator('[data-platform-tag="anthropic"]').waitFor({ timeout: 10000 })
  const tags = avail.locator("[data-platform-tag]")
  const n = await tags.count()
  if (n < 3 || await tags.locator("img[data-platform]").count() !== n) throw new Error(`可用性每行都要有平台图标：${n} 行`)
  const lefts = await tags.evaluateAll((els) => els.map((e) => Math.round(e.querySelector("img").getBoundingClientRect().left)))
  if (new Set(lefts).size !== 1) throw new Error(`可用性的图标没对齐：${lefts.join(",")}`)
  if ((await avail.innerText()).includes("Compatible")) throw new Error("可用性还按插件分")
  await page.waitForTimeout(300)
  await avail.screenshot({ path: path.join(shots, "pluginid-availability-light.png") })
  const dist = page.locator('[data-slot="card"]').filter({ has: page.getByText("分布", { exact: true }) }).first()
  await dist.getByRole("button", { name: "平台", exact: true }).click()
  await dist.locator('[data-platform-tag="anthropic"]').waitFor({ timeout: 10000 })
  await page.waitForTimeout(300)
  await dist.screenshot({ path: path.join(shots, "pluginid-distribution-light.png") })
  await page.emulateMedia({ colorScheme: "dark" })
  await page.waitForTimeout(500)
  await avail.screenshot({ path: path.join(shots, "pluginid-availability-dark.png") })
  await dist.screenshot({ path: path.join(shots, "pluginid-distribution-dark.png") })
  await page.emulateMedia({ colorScheme: "light" })
  // 环形图只有一块时不加描边、间隔，画成完整的环（用户 11-27 报顶上有缺口）。找一个只有一块的分法（例如 Token 按用户）。
  const sectors = dist.locator(".recharts-pie-sector path")
  let one = ""
  for (const measure of ["Token", "请求数"]) {
    await dist.getByRole("button", { name: measure, exact: true }).click()
    for (const by of ["用户", "API 密钥", "模型", "账号", "平台"]) {
      await dist.getByRole("button", { name: by, exact: true }).click()
      await page.waitForTimeout(200)
      if (await sectors.count() === 1) { one = `${measure}按${by}`; break }
    }
    if (one) break
  }
  if (!one) throw new Error("找不到只有一块的分法")
  if ((await sectors.first().getAttribute("stroke")) !== "none") throw new Error("只有一块时环上还有描边")
  await dist.screenshot({ path: path.join(shots, "donut-single-light.png") })
  await page.emulateMedia({ colorScheme: "dark" })
  await page.waitForTimeout(500)
  await dist.screenshot({ path: path.join(shots, "donut-single-dark.png") })
  await dist.getByRole("button", { name: "请求数", exact: true }).click()
  let many = ""
  for (const by of ["用户", "API 密钥", "账号", "模型", "平台"]) {
    await dist.getByRole("button", { name: by, exact: true }).click()
    await page.waitForTimeout(200)
    if (await sectors.count() >= 2) { many = by; break }
  }
  if (!many) throw new Error("找不到有几块的分法")
  if ((await sectors.first().getAttribute("stroke")) === "none") throw new Error("几块时扇区之间应有描边")
  await dist.screenshot({ path: path.join(shots, "donut-multi-dark.png") })
  await page.emulateMedia({ colorScheme: "light" })
  await page.waitForTimeout(300)
  await dist.screenshot({ path: path.join(shots, "donut-multi-light.png") })
  current = "requests·平台"
  await page.goto(`${base}/requests`)
  await page.getByRole("row").filter({ hasText: "e2e-key" }).locator('[data-platform-tag="anthropic"]').first().waitFor({ timeout: 10000 })
  await page.waitForTimeout(300)
  await shot("pluginid-requests")
  log("仪表盘可用性、分布按平台（图标对齐），请求记录的账号列带平台标签")

  // 8. 接入设置（平台设置 / 客户端设置）：无“对比官方”，本层改过的项才有“重置”；保存先检查再确认写入。
  current = "settings·平台设置"
  const saveBar = page.locator('[data-slot="save-bar"]')
  const diffBox = dialogs.getByLabel("改动", { exact: true })
  const yaml = () => fs.readFileSync(path.join(dir, "rosetta.yaml"), "utf8")
  await page.goto(`${base}/settings?kind=platform&type=anthropic`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  await page.getByRole("heading", { name: "Anthropic", exact: true }).waitFor({ timeout: 10000 })
  if (await page.getByRole("button", { name: /对比官方/ }).count()) throw new Error("设置页还有“对比官方”按钮")
  if (await page.locator('[data-type-item]').count() !== 8) throw new Error("平台设置列表不是 8 个平台")
  const countTokens = page.getByRole("combobox", { name: "Token 计数方式" })
  await countTokens.click()
  await page.getByRole("option", { name: "转发", exact: true }).click()
  await saveBar.waitFor({ timeout: 5000 })
  if (!(await page.locator('[data-reset="Token 计数方式"]').isVisible())) throw new Error("改过的项没有重置按钮")
  await saveBar.getByRole("button", { name: "取消", exact: true }).click()
  await page.goto(`${base}/settings?kind=platform&type=google`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  await page.getByRole("heading", { name: "Google", exact: true }).waitFor({ timeout: 10000 })
  if (await page.getByText(/模拟 Antigravity CLI/).count() === 0) throw new Error("Google 没显示模拟 Antigravity CLI")
  await page.getByRole("tab", { name: "客户端设置" }).click()
  await page.locator('[data-type-item="codex_cli"]').click()
  await page.getByRole("heading", { name: "Codex", exact: true }).waitFor({ timeout: 10000 })
  if (!(await page.locator("body").innerText()).includes("/v1/responses")) throw new Error("客户端设置没有显示生效路径")
  if (await page.getByLabel(/^(Messages|Responses|Chat Completions) 地址$/).count()) throw new Error("客户端设置不该出现平台地址字段")
  // 改一个平台选项：保存 → 确认 diff → 写入 rosetta.yaml
  await page.goto(`${base}/settings?kind=platform&type=deepseek`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  await page.getByRole("heading", { name: "DeepSeek", exact: true }).waitFor({ timeout: 10000 })
  if (await page.getByLabel("Messages 地址").inputValue() !== "https://api.deepseek.com/anthropic") throw new Error("DeepSeek Messages 默认地址不对")
  if (await page.getByLabel("Chat Completions 地址").inputValue() !== "https://api.deepseek.com") throw new Error("DeepSeek Chat 默认地址不对")
  await page.getByLabel("Messages 地址").fill("https://api.deepseek.com/anthropic-e2e")
  await saveBar.getByRole("button", { name: "保存", exact: true }).click()
  await diffBox.waitFor({ timeout: 10000 })
  await dialogs.getByRole("button", { name: "保存", exact: true }).click()
  await saveBar.waitFor({ state: "detached", timeout: 10000 })
  if (!yaml().includes("base_url_claude: https://api.deepseek.com/anthropic-e2e")) throw new Error("rosetta.yaml 没写入 Messages 地址")
  await page.locator('[data-reset="Messages 地址"]').click()
  const cl = page.getByLabel("模型白名单").first()
  await cl.fill("deepseek-e2e-*")
  await saveBar.getByRole("button", { name: "保存", exact: true }).click()
  await diffBox.waitFor({ timeout: 10000 })
  if (!(await diffBox.innerText()).includes("deepseek-e2e-*")) throw new Error("保存确认里没有模型白名单改动")
  await dialogs.getByRole("button", { name: "保存", exact: true }).click()
  await saveBar.waitFor({ state: "detached", timeout: 10000 })
  if (!yaml().includes("deepseek-e2e-*")) throw new Error("rosetta.yaml 没写入模型白名单")
  await page.locator('[data-reset="模型白名单"]').click()
  if (await page.locator('[data-reset="模型白名单"]').count()) throw new Error("重置后还显示重置按钮")
  log("接入设置：无对比官方、按项重置、客户端设置、保存确认写入")

  // 8r. 路由页：新建规则、上移、模拟
  current = "routing·规则"
  await page.goto(`${base}/routing`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  await page.getByRole("button", { name: "新建规则" }).first().click()
  const ruleDlg = page.getByRole("dialog")
  await ruleDlg.getByLabel("模型匹配模式").fill("zz-e2e-*")
  await ruleDlg.getByRole("combobox", { name: "阶段 1 目标 1", exact: true }).click()
  await page.getByRole("option").filter({ hasText: "平台目标" }).first().click()
  await ruleDlg.getByLabel("选择策略").click()
  await page.getByRole("option", { name: "按顺序选择", exact: true }).click()
  await ruleDlg.getByRole("button", { name: "保存规则", exact: true }).click()
  await page.locator('[data-rule]').filter({ hasText: "zz-e2e-*" }).waitFor({ timeout: 10000 })
  await page.getByLabel("模拟的模型名").fill("zz-e2e-1")
  await page.getByRole("button", { name: "模拟", exact: true }).click()
  await page.locator('[data-slot="routing-sim-result"]').waitFor({ timeout: 10000 })
  const simText = await page.locator('[data-slot="routing-sim-result"]').innerText()
  if (!simText.includes("zz-e2e-*") || !simText.includes("按顺序选择")) throw new Error(`路由模拟没有命中新建规则：${simText.slice(0, 200)}`)
  log("路由页：新建规则、模拟显示命中与候选")

  // 8e. 令牌刷新（v2-refresh）：号卡片的令牌一行；卡片上“刷新令牌”：cc11 刷成功，cc12 授权已撤销；批量刷新。
  current = "accounts·刷新令牌"
  await page.goto(`${base}/accounts`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  const cc11 = page.locator('[data-account="cc11"]')
  const cc12 = page.locator('[data-account="cc12"]')
  await cc11.locator('[data-slot="token-line"]').getByText(/令牌 3h\d+m 后过期/).waitFor({ timeout: 10000 })
  await cardMenu("cc11", "刷新令牌")
  await page.getByText("cc11 令牌已刷新").waitFor({ timeout: 15000 })
  await cc11.locator('[data-slot="token-line"]').getByText(/令牌 3h\d+m 后过期 · \d\d:\d\d 已刷新/).waitFor({ timeout: 10000 })
  if (refreshes !== 1) throw new Error(`cc11 应刷 1 次，假上游换了 ${refreshes} 次`)
  await cc11.scrollIntoViewIfNeeded()
  await cc11.screenshot({ path: path.join(shots, "refresh-card-ok.png") })
  await cardMenu("cc12", "刷新令牌")
  await page.getByText("cc12 刷新令牌失败：授权已撤销").waitFor({ timeout: 15000 })
  await cc12.locator('[data-slot="token-line"]').getByText("刷新令牌失败：授权已撤销").waitFor({ timeout: 10000 })
  await cc12.locator('[data-slot="token-line"]').getByText("需要重新授权").waitFor()
  await cc12.getByRole("button", { name: "cc12 的更多操作" }).click()
  await page.getByRole("menuitem", { name: "重新授权", exact: true }).waitFor() // 重新授权在“更多”菜单里
  await page.keyboard.press("Escape")
  await page.getByRole("menu").waitFor({ state: "hidden" }) // 菜单收起有动画：收完再点别的，不然遮罩挡住点击
  await cc12.scrollIntoViewIfNeeded()
  await cc12.screenshot({ path: path.join(shots, "refresh-card-failed.png") })
  await page.screenshot({ path: path.join(shots, "refresh-cards.png"), fullPage: true })
  log("号卡片：cc11 手动刷新成功（显示几点刷过），cc12 授权已撤销（带重新登录）")
  await page.getByRole("checkbox", { name: "选择 cc11" }).click()
  await page.getByRole("checkbox", { name: "选择 cc12" }).click()
  await page.getByRole("button", { name: "刷新令牌" }).last().click()
  await page.getByText(/已刷新令牌 1 个账号；cc12：需要重新授权/).waitFor({ timeout: 15000 })
  if (refreshes !== 2) throw new Error(`批量刷新后假上游应换了 2 次，实际 ${refreshes} 次`)
  await page.screenshot({ path: path.join(shots, "refresh-batch.png") })
  await page.getByRole("button", { name: "取消选择" }).click()
  log("批量刷新令牌：cc11 刷好，cc12 写明原因")

  // 8e2. 重置卡（用户 11-27 定）：卡片统计行写“票据图标 4 · 3d14h”，悬停看完整的话；列表的“重置卡”列同样写；
  //      列表能在“列设置”里勾出每一列（卡片上有的每一项都有一列）。防再丢：有卡时这一项必须出现。
  current = "accounts·重置卡"
  await cardMenu("cc11", "查询额度")
  const cardsItem = cc11.locator('[data-slot="today-stats"] [data-slot="cards"]')
  await cardsItem.getByText(/^4 · 3d14h$/).waitFor({ timeout: 15000 })
  const cardsTitle = await cardsItem.getAttribute("title")
  if (!/^重置卡 4 张，最早 \d\d-\d\d \d\d:\d\d 到期/.test(cardsTitle ?? "")) throw new Error(`重置卡悬停的话：${cardsTitle}`)
  if (await cc11.getByText(/重置卡 \d+ 张 ·/).count() !== 0) throw new Error("卡片上不该再写长句“重置卡 N 张 · …”")
  if (await page.getByText(/点数/).count() !== 0) throw new Error("点数 11-27 去掉了，页面上不该出现")
  await cc11.scrollIntoViewIfNeeded()
  await page.waitForTimeout(300)
  await cc11.screenshot({ path: path.join(shots, "cards-ticket-light.png") })
  await page.emulateMedia({ colorScheme: "dark" })
  await page.waitForTimeout(500)
  await cc11.screenshot({ path: path.join(shots, "cards-ticket-dark.png") })
  await page.emulateMedia({ colorScheme: "light" })
  await page.getByRole("button", { name: "列表", exact: true }).click()
  await page.getByRole("button", { name: "列设置" }).click()
  const colItems = page.getByRole("menuitemcheckbox")
  const colNames = (await colItems.allInnerTexts()).map((t) => t.trim())
  for (const want of ["平台", "产品预设", "认证方式", "计费方式", "套餐名", "状态", "用量", "今日 Token", "缓存命中", "重置卡", "余额", "并发数", "代理", "模型数", "订阅到期", "令牌过期", "最近使用"]) {
    if (!colNames.includes(want)) throw new Error(`列设置里没有“${want}”：${colNames.join("、")}`)
  }
  for (const item of await colItems.all()) {
    if ((await item.getAttribute("aria-checked")) !== "true") await item.click()
  }
  await page.keyboard.press("Escape")
  const heads = (await page.locator('[data-slot="data-table"] thead th').allInnerTexts()).map((t) => t.trim())
  for (const want of colNames) {
    if (!heads.includes(want)) throw new Error(`勾上以后表头没有“${want}”：${heads.join("、")}`)
  }
  const cc11Row = page.locator('tr').filter({ has: page.getByText("cc11", { exact: true }) }).first()
  await cc11Row.locator('[data-slot="cards"]').getByText(/^4 · 3d14h$/).waitFor({ timeout: 10000 })
  await page.waitForTimeout(300)
  await page.screenshot({ path: path.join(shots, "accounts-list-all-columns-light.png"), fullPage: true })
  await page.emulateMedia({ colorScheme: "dark" })
  await page.waitForTimeout(500)
  await page.screenshot({ path: path.join(shots, "accounts-list-all-columns-dark.png"), fullPage: true })
  await page.emulateMedia({ colorScheme: "light" })
  await page.getByRole("button", { name: "列设置" }).click()
  for (const item of await page.getByRole("menuitemcheckbox").all()) {
    const name = (await item.innerText()).trim()
    const on = (await item.getAttribute("aria-checked")) === "true"
    const def = !["缓存命中", "并发数", "代理", "自定义设置", "模型数", "令牌过期", "最近使用", "创建时间"].includes(name)
    if (on !== def) await item.click() // 回到默认的列（后面的检查按默认列）
  }
  await page.keyboard.press("Escape")
  await page.getByRole("button", { name: "卡片", exact: true }).click()
  log("重置卡：卡片写“图标 4 · 3d14h”、悬停看完整；列表“重置卡”列同样；列设置能勾出卡片上的每一项")

  // 8f. 账号卡片（用户 11-26 定）：底部只有“编辑”“更多”和调度开关，没有单独的图标按钮；“调度”不竖排；
  //     卡片上的错误是一句短话（例“同步失败：代理连不上”“同步失败：令牌无效”），原文点“详情”展开。
  //     截图：卡片布局浅色、深色，“更多”菜单展开，错误详情展开，列表布局。
  current = "accounts·卡片"
  await page.goto(`${base}/accounts`)
  await page.waitForLoadState("networkidle").catch(() => undefined)
  const firstCard = page.locator("[data-account]").first()
  await firstCard.waitFor({ timeout: 10000 })
  for (const card of await page.locator("[data-account]").all()) {
    const icons = await card.locator('[data-slot="card-footer"] button:not([role="switch"])').evaluateAll((bs) => bs.filter((x) => !x.textContent.trim()).length)
    if (icons !== 0) throw new Error(`卡片 ${await card.getAttribute("data-account")} 底部还有 ${icons} 个图标按钮`)
    const label = card.getByText("调度", { exact: true }) // 开关 v0.1.6 起叫“调度”（关掉是暂停）
    const box = await label.boundingBox()
    if (box && box.height > box.width) throw new Error(`卡片 ${await card.getAttribute("data-account")} 的“调度”被挤成竖排`)
  }
  const proxied = page.locator("[data-account]").filter({ hasText: "同步失败：代理连不上" }).first()
  await proxied.waitFor({ timeout: 10000 })
  await page.locator("[data-account]").filter({ hasText: "同步失败：令牌无效" }).first().waitFor({ timeout: 10000 })
  if (await page.getByText(/proxyconnect/).count() !== 0) throw new Error("错误原文不该直接显示在卡片上")
  await page.waitForTimeout(300)
  await shot("cards-light")
  await page.emulateMedia({ colorScheme: "dark" })
  await page.waitForTimeout(500)
  await shot("cards-dark")
  await page.emulateMedia({ colorScheme: "light" })
  await proxied.getByRole("button", { name: "详情", exact: true }).click()
  await proxied.getByText(/proxyconnect/).waitFor({ timeout: 5000 })
  await proxied.scrollIntoViewIfNeeded()
  await proxied.screenshot({ path: path.join(shots, "card-error-detail.png") })
  await page.getByRole("button", { name: "ak01 的更多操作" }).click()
  await page.getByRole("menuitem", { name: "删除", exact: true }).waitFor()
  const items = await page.getByRole("menuitem").allInnerTexts()
  if (items.map((t) => t.trim()).at(-1) !== "删除") throw new Error(`“删除”要在菜单最后：${items.join(",")}`)
  await page.waitForTimeout(300)
  await page.screenshot({ path: path.join(shots, "card-more-menu.png") })
  await page.keyboard.press("Escape")
  await page.getByRole("button", { name: "列表", exact: true }).click()
  await page.getByRole("button", { name: "ak01 的更多操作" }).waitFor({ timeout: 10000 })
  await page.waitForTimeout(300)
  await shot("accounts-list")
  await page.getByRole("button", { name: "卡片", exact: true }).click()
  log("账号卡片：底部只有编辑、更多、调度；错误一句短话，原文点详情看；列表布局同一个“更多”菜单")

  // 9. 登出
  current = "logout"
  await page.locator('[data-sidebar="footer"] [data-sidebar="menu-button"]').click()
  await page.getByRole("menuitem", { name: "退出登录" }).click()
  await page.waitForURL(/\/login/)
  log("登出成功")

  up.close()
}

let code = 0
try {
  await main()
  log("主流程通过：登录 → 建 key → /v1/messages → 请求记录")
} catch (err) {
  code = 1
  console.error("[e2e] 主流程失败：", err instanceof Error ? err.message : err)
  console.error("[e2e] rosetta 日志：", path.join(dir, "rosetta.log"))
  await page?.screenshot({ path: path.join(shots, "failed.png"), fullPage: true }).catch(() => undefined)
} finally {
  const lines = [...new Set(problems.map((p) => `  [${p.page}] ${p.kind}：${p.text}`))]
  if (lines.length) {
    log(`逐页巡检看到 ${lines.length} 个问题：`)
    for (const line of lines) console.log(line)
  } else log("逐页巡检没看到错误")
  log("截图在", shots)
  if (browser) {
    // connectOverCDP 时 browser.close() 只断开；用 CDP 让浏览器自己退出（WSL 里杀不到 Windows 进程）。
    const cdp = await browser.newBrowserCDPSession().catch(() => null)
    await cdp?.send("Browser.close").catch(() => undefined)
    await browser.close().catch(() => undefined)
  }
  if (winProfile) {
    // 浏览器退出后才放开用户目录：等调试口关掉再删。
    await waitFor("浏览器退出", async () => !(await fetch(`http://127.0.0.1:${cdpPort}/json/version`).then(() => true, () => false)), 10000).catch(() => undefined)
    await new Promise((r) => setTimeout(r, 1000))
    try {
      fs.rmSync(winProfile, { recursive: true, force: true })
    } catch (err) {
      log("删浏览器的用户目录没成功，可以手动删：", winProfile, String(err))
    }
  }
  for (const c of children) c.kill("SIGTERM")
  // 成功时删临时目录（截图不在 E2E_SHOTS 时也跟着删）；失败时留着看 rosetta.log。
  if (!process.env.E2E_KEEP && code === 0) fs.rmSync(dir, { recursive: true, force: true })
  process.exit(code)
}
