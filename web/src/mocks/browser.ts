/**
 * 模拟模式的入口：在浏览器里起 Mock Service Worker，拦截 /admin/api/*。只在 npm run dev:mock 时由 main.tsx 动态加载；
 * 生产构建里 import.meta.env.MODE 不是 "mock"，这段动态 import 被删掉，产物里没有 msw 和模拟数据。
 */
import { setupWorker } from "msw/browser"

import { handlers } from "@/mocks/handlers"

export async function startMock() {
  const worker = setupWorker(...handlers)
  await worker.start({
    serviceWorker: { url: `${import.meta.env.BASE_URL}mockServiceWorker.js`, options: { scope: import.meta.env.BASE_URL } },
    onUnhandledRequest: "bypass",
    quiet: true,
  })
}
