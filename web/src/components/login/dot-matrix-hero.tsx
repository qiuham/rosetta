// 登录页左边的动态点阵和欢迎语。画法照搬 CLI Proxy API 管理面板的 src/pages/login/DotMatrixHero.tsx（MIT 许可，
// 许可证原文见 dot-matrix.ts 文件头）。改了：样式用 Tailwind；主题跟 next-themes，监听 <html> 的 class。
import { useEffect, useRef } from "react"

import { TONE_DIM, TONE_MID, applyReveal, createDotGrid, sampleDotTargets, type DotGrid } from "./dot-matrix"

/** 欢迎语。品牌标语不翻译，照 CPA。 */
export const HERO_TITLE = "Welcome to Rosetta."

/** 点色读 CSS 变量 --login-dot；读不到时用深色版的点色。 */
const FALLBACK_DOT_COLOR = "#e2e8f0"
/** 窄屏（≤ 768 像素）时点阵是页面顶上的一条横幅。 */
const COMPACT_QUERY = "(max-width: 768px)"
const FRAME_INTERVAL_MS = 1000 / 30
/** 系统设了“减少动态效果”时画的固定时刻（秒），避开开场。 */
const STATIC_TIME = 4

const readDotColor = (element: Element) => getComputedStyle(element).getPropertyValue("--login-dot").trim() || FALLBACK_DOT_COLOR

function paintIntro(context: CanvasRenderingContext2D, grid: DotGrid, targets: Float32Array, elapsed: number, color: string) {
  context.clearRect(0, 0, grid.width, grid.height)
  context.fillStyle = color
  for (let i = 0; i < targets.length; i += 1) {
    const alpha = applyReveal(targets[i], grid.revealAt[i], elapsed)
    if (alpha <= 0) continue
    context.globalAlpha = alpha
    context.fillRect(grid.xs[i], grid.ys[i], grid.dotSize, grid.dotSize)
  }
  context.globalAlpha = 1
}

/** 平时只有两档亮度：按档分两遍画，不逐点切 globalAlpha。 */
function paintSteady(context: CanvasRenderingContext2D, grid: DotGrid, targets: Float32Array, color: string) {
  context.clearRect(0, 0, grid.width, grid.height)
  context.fillStyle = color
  for (const tone of [Math.fround(TONE_DIM), Math.fround(TONE_MID)]) {
    context.globalAlpha = tone
    for (let i = 0; i < targets.length; i += 1) {
      if (targets[i] === tone) context.fillRect(grid.xs[i], grid.ys[i], grid.dotSize, grid.dotSize)
    }
  }
  context.globalAlpha = 1
}

/** 跑动画：最多每秒 30 帧；标签页隐藏或滚出屏幕就停；减少动态效果时只画一帧。返回清理函数。 */
function animate(canvas: HTMLCanvasElement, context: CanvasRenderingContext2D) {
  const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)").matches ?? false
  let grid = createDotGrid(0, 0)
  let targets = new Float32Array(0)
  let frameId = 0
  let running = false
  let visible = true
  let startTime: number | null = null
  let lastPaint = -Infinity
  let clock = 0
  let dotColor = readDotColor(canvas)

  const render = (time: number, intro: boolean) => {
    sampleDotTargets(grid, time, targets)
    if (intro) paintIntro(context, grid, targets, time, dotColor)
    else paintSteady(context, grid, targets, dotColor)
  }
  const redraw = () => (reduced ? render(STATIC_TIME, false) : render(clock, clock < grid.introDuration))
  const tick = (now: number) => {
    frameId = requestAnimationFrame(tick)
    if (now - lastPaint < FRAME_INTERVAL_MS) return
    lastPaint = now
    if (startTime === null) startTime = now - clock * 1000
    clock = (now - startTime) / 1000
    render(clock, clock < grid.introDuration)
  }
  const start = () => {
    if (running || reduced || !visible || document.hidden || targets.length === 0) return
    running = true
    startTime = null // 暂停后从暂停处的时钟接着走，云不跳
    frameId = requestAnimationFrame(tick)
  }
  const stop = () => {
    running = false
    cancelAnimationFrame(frameId)
  }
  const resize = () => {
    const rect = canvas.getBoundingClientRect()
    const dpr = Math.min(window.devicePixelRatio || 1, 2)
    canvas.width = Math.round(rect.width * dpr)
    canvas.height = Math.round(rect.height * dpr)
    context.setTransform(dpr, 0, 0, dpr, 0, 0)
    const compact = window.matchMedia?.(COMPACT_QUERY).matches ?? false
    grid = createDotGrid(rect.width, rect.height, { origin: compact ? "top-right" : "bottom-right" })
    targets = new Float32Array(grid.columns * grid.rows)
    redraw() // 改画布尺寸会清空内容，马上补画当前帧
    start()
  }
  const onVisibility = () => (document.hidden ? stop() : start())

  // 换深浅色：换点色，马上重画当前帧。
  const themeObserver = new MutationObserver(() => {
    dotColor = readDotColor(canvas)
    redraw()
  })
  themeObserver.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] })
  resize()
  const resizeObserver = new ResizeObserver(resize)
  resizeObserver.observe(canvas)
  const intersectionObserver = new IntersectionObserver(([entry]) => {
    visible = entry?.isIntersecting ?? true
    if (visible) start()
    else stop()
  })
  intersectionObserver.observe(canvas)
  document.addEventListener("visibilitychange", onVisibility)
  return () => {
    stop()
    resizeObserver.disconnect()
    intersectionObserver.disconnect()
    themeObserver.disconnect()
    document.removeEventListener("visibilitychange", onVisibility)
  }
}

export function DotMatrixHero() {
  const canvasRef = useRef<HTMLCanvasElement | null>(null)
  useEffect(() => {
    const canvas = canvasRef.current
    const context = canvas?.getContext("2d")
    if (!canvas || !context) return
    return animate(canvas, context)
  }, [])
  return (
    <div className="absolute inset-0 isolate overflow-hidden bg-(--login-bg)">
      <canvas
        ref={canvasRef}
        aria-hidden="true"
        className="pointer-events-none absolute inset-0 block size-full mask-[linear-gradient(to_bottom,rgb(0_0_0/0.3)_0,#000_80px,#000_42%,transparent_100%)] md:mask-[linear-gradient(to_right,#000_calc(100%-120px),transparent)]"
      />
      <p
        lang="en"
        className="login-hero-title absolute right-[clamp(32px,7%,96px)] bottom-[clamp(40px,11%,120px)] z-10 m-0 hidden max-w-[calc(100%-64px)] text-right text-[clamp(26px,2.6vw,48px)] leading-[1.15] font-bold tracking-[-0.01em] text-(--login-title) md:block"
      >
        {HERO_TITLE}
      </p>
    </div>
  )
}
