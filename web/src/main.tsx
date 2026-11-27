import { StrictMode } from "react"
import { createRoot } from "react-dom/client"
import { ThemeProvider } from "next-themes"

import "./index.css"
import App from "./App.tsx"

async function main() {
  // 模拟模式（npm run dev:mock）：先起 Mock Service Worker，再渲染。生产构建里这一段被删掉。
  if (import.meta.env.MODE === "mock") {
    const { startMock } = await import("./mocks/browser")
    await startMock()
  }
  createRoot(document.getElementById("root")!).render(
    <StrictMode>
      <ThemeProvider attribute="class" defaultTheme="system" enableSystem storageKey="rosetta-theme" disableTransitionOnChange>
        <App />
      </ThemeProvider>
    </StrictMode>,
  )
}

void main()
