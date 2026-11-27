import react from '@vitejs/plugin-react'
import tailwindcss from '@tailwindcss/vite'
import fs from 'node:fs'
import path from 'node:path'
import { defineConfig, type Plugin } from 'vite'

// 网页挂在 rosetta 的 /admin/ 下（登录页 /admin/login，各页 /admin/accounts……）；接口在 /admin/api/，模型入口在 /v1/。
// 产物写进 admin/dist/app，由 go:embed 嵌进程序。
// 开发时（npm run dev）把 /admin/api 转给本机的 rosetta serve，地址用环境变量 ROSETTA_URL 改。
// 模拟模式（npm run dev:mock，即 --mode mock）：不转发，由浏览器里的 Mock Service Worker 回假数据（src/mocks）。

/** 网页的前缀：和 admin/admin.go 挂的 /admin/ 一致。 */
const base = '/admin/'

/** 模拟模式下在 /admin/mockServiceWorker.js 提供 msw 的 worker 脚本。不放进 public/，免得进构建产物。 */
function mockWorker(): Plugin {
  const file = path.resolve(process.cwd(), 'node_modules/msw/lib/mockServiceWorker.js')
  return {
    name: 'rosetta-mock-worker',
    configureServer(server) {
      server.middlewares.use(`${base}mockServiceWorker.js`, (_req, res) => {
        res.setHeader('Content-Type', 'text/javascript')
        res.setHeader('Service-Worker-Allowed', base)
        res.end(fs.readFileSync(file))
      })
    },
  }
}

export default defineConfig(({ mode }) => ({
  base,
  plugins: [react(), tailwindcss(), ...(mode === 'mock' ? [mockWorker()] : [])],
  resolve: { alias: { '@': path.resolve(process.cwd(), 'src') } },
  build: { outDir: '../admin/dist/app', emptyOutDir: true, chunkSizeWarningLimit: 1500 },
  server: mode === 'mock' ? {} : { proxy: { [`${base}api`]: process.env.ROSETTA_URL ?? 'http://127.0.0.1:3000' } },
}))
