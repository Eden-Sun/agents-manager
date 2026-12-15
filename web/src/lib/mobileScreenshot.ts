export interface RectBox {
  x: number
  y: number
  w: number
  h: number
  color: string
}

export interface QuadTapOptions {
  tapCount?: number
  maxIntervalMs?: number
  maxWindowMs?: number
  maxDriftPx?: number
  maxMovePx?: number
  now?: () => number
  onTrigger: () => void
}

export interface TapPoint {
  x: number
  y: number
  pointerId: number
  isPrimary?: boolean
  target?: EventTarget | null
}

export interface QuadTapDetector {
  onPointerDown: (point: TapPoint) => void
  onPointerMove: (point: TapPoint) => void
  onPointerUp: (point: TapPoint) => void
  onPointerCancel: () => void
  reset: () => void
}

const DEFAULT_TAP_COUNT = 2
const DEFAULT_MAX_INTERVAL_MS = 320
const DEFAULT_MAX_WINDOW_MS = 380
const DEFAULT_MAX_DRIFT_PX = 48
const DEFAULT_MAX_MOVE_PX = 14

export const SCREENSHOT_OVERLAY_ATTR = 'data-screenshot-overlay'

export function isIgnoredTapTarget(target: EventTarget | null | undefined): boolean {
  if (!target || typeof (target as Element).closest !== 'function') return false
  const el = target as Element
  return Boolean(
    el.closest(
      `button, a, label, summary, [role="button"], input, textarea, select, [contenteditable="true"], [${SCREENSHOT_OVERLAY_ATTR}]`,
    ),
  )
}

export function createQuadTapDetector(options: QuadTapOptions): QuadTapDetector {
  const tapCount = options.tapCount ?? DEFAULT_TAP_COUNT
  const maxIntervalMs = options.maxIntervalMs ?? DEFAULT_MAX_INTERVAL_MS
  const maxWindowMs = options.maxWindowMs ?? DEFAULT_MAX_WINDOW_MS
  const maxDriftPx = options.maxDriftPx ?? DEFAULT_MAX_DRIFT_PX
  const maxMovePx = options.maxMovePx ?? DEFAULT_MAX_MOVE_PX
  const now = options.now ?? (() => Date.now())

  let activePointer: { id: number; x: number; y: number; moved: boolean } | null = null
  let taps: { t: number; x: number; y: number }[] = []

  const reset = () => {
    activePointer = null
    taps = []
  }

  const onPointerDown = (point: TapPoint) => {
    if (point.isPrimary === false) {
      activePointer = null
      return
    }
    if (isIgnoredTapTarget(point.target)) {
      reset()
      return
    }
    activePointer = { id: point.pointerId, x: point.x, y: point.y, moved: false }
  }

  const onPointerMove = (point: TapPoint) => {
    if (!activePointer || activePointer.id !== point.pointerId) return
    if (Math.hypot(point.x - activePointer.x, point.y - activePointer.y) > maxMovePx) {
      activePointer.moved = true
    }
  }

  const onPointerUp = (point: TapPoint) => {
    if (!activePointer || activePointer.id !== point.pointerId) return
    const moved =
      activePointer.moved ||
      Math.hypot(point.x - activePointer.x, point.y - activePointer.y) > maxMovePx
    activePointer = null
    if (moved) {
      taps = []
      return
    }
    if (isIgnoredTapTarget(point.target)) {
      taps = []
      return
    }

    const t = now()
    if (taps.length > 0) {
      const prev = taps[taps.length - 1]
      const first = taps[0]
      const tooSlow = t - prev.t > maxIntervalMs || t - first.t > maxWindowMs
      const tooFar = Math.hypot(point.x - first.x, point.y - first.y) > maxDriftPx
      if (tooSlow || tooFar) {
        taps = []
      }
    }

    taps.push({ t, x: point.x, y: point.y })
    if (taps.length >= tapCount) {
      taps = []
      options.onTrigger()
    }
  }

  const onPointerCancel = () => {
    activePointer = null
  }

  return { onPointerDown, onPointerMove, onPointerUp, onPointerCancel, reset }
}

export function normalizeRect(
  startX: number,
  startY: number,
  endX: number,
  endY: number,
  color: string,
): RectBox | null {
  const clamp = (v: number) => Math.max(0, Math.min(1, v))
  const x1 = clamp(startX)
  const y1 = clamp(startY)
  const x2 = clamp(endX)
  const y2 = clamp(endY)
  const x = Math.min(x1, x2)
  const y = Math.min(y1, y2)
  const w = Math.abs(x2 - x1)
  const h = Math.abs(y2 - y1)
  if (w < 0.015 || h < 0.015) return null
  return { x, y, w, h, color }
}

export function screenshotFileName(date = new Date()): string {
  const pad = (n: number) => String(n).padStart(2, '0')
  const stamp = `${date.getFullYear()}${pad(date.getMonth() + 1)}${pad(date.getDate())}-${pad(date.getHours())}${pad(date.getMinutes())}${pad(date.getSeconds())}`
  return `screenshot-${stamp}.png`
}

export async function captureViewportCanvas(): Promise<HTMLCanvasElement> {
  const { domToCanvas } = await import('modern-screenshot')
  const width = window.innerWidth
  const height = window.innerHeight
  const scale = Math.min(window.devicePixelRatio || 1, 2)
  const bg = getComputedStyle(document.body).backgroundColor || '#111111'
  return domToCanvas(document.body, {
    width,
    height,
    scale,
    backgroundColor: bg === 'rgba(0, 0, 0, 0)' ? '#111111' : bg,
    filter: (node) =>
      !(node instanceof Element && node.hasAttribute(SCREENSHOT_OVERLAY_ATTR)),
  })
}

export async function renderAnnotatedScreenshot(
  source: HTMLCanvasElement,
  boxes: readonly RectBox[],
): Promise<File> {
  const out = document.createElement('canvas')
  out.width = source.width
  out.height = source.height
  const ctx = out.getContext('2d')
  if (!ctx) throw new Error('canvas_2d_unavailable')

  ctx.drawImage(source, 0, 0)
  const lineWidth = Math.max(3, Math.round(Math.min(out.width, out.height) * 0.009))
  for (const box of boxes) {
    const rx = Math.round(box.x * out.width)
    const ry = Math.round(box.y * out.height)
    const rw = Math.round(box.w * out.width)
    const rh = Math.round(box.h * out.height)
    ctx.save()
    ctx.lineWidth = lineWidth
    ctx.strokeStyle = box.color
    ctx.shadowColor = 'rgba(0, 0, 0, 0.45)'
    ctx.shadowBlur = Math.max(2, Math.round(lineWidth * 0.8))
    ctx.strokeRect(rx, ry, rw, rh)
    ctx.restore()
  }

  const blob = await new Promise<Blob>((resolve, reject) => {
    out.toBlob(
      (b) => (b ? resolve(b) : reject(new Error('canvas_encode_failed'))),
      'image/png',
    )
  })
  return new File([blob], screenshotFileName(), { type: 'image/png' })
}
