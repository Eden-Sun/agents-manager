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
  return `screenshot-${stamp}.jpg`
}

type ModernScreenshotModule = typeof import('modern-screenshot')

let screenshotModulePromise: Promise<ModernScreenshotModule> | null = null

export function preloadScreenshot(): Promise<ModernScreenshotModule> {
  if (!screenshotModulePromise) {
    screenshotModulePromise = import('modern-screenshot').catch((e) => {
      screenshotModulePromise = null
      throw e
    })
  }
  return screenshotModulePromise
}

export interface CropRect {
  x: number
  y: number
  w: number
  h: number
}

export const MIN_CROP = 0.08

export const FULL_CROP: CropRect = { x: 0, y: 0, w: 1, h: 1 }

export type CropHandle = 'nw' | 'n' | 'ne' | 'e' | 'se' | 's' | 'sw' | 'w' | 'move'

export function clampCrop(crop: CropRect): CropRect {
  const w = Math.max(MIN_CROP, Math.min(1, crop.w))
  const h = Math.max(MIN_CROP, Math.min(1, crop.h))
  const x = Math.max(0, Math.min(1 - w, crop.x))
  const y = Math.max(0, Math.min(1 - h, crop.y))
  return { x, y, w, h }
}

export function applyCropDrag(
  crop: CropRect,
  handle: CropHandle,
  start: { x: number; y: number },
  current: { x: number; y: number },
): CropRect {
  const dx = current.x - start.x
  const dy = current.y - start.y
  if (handle === 'move') {
    return clampCrop({ ...crop, x: crop.x + dx, y: crop.y + dy })
  }
  let { x, y, w, h } = crop
  const right = x + w
  const bottom = y + h
  if (handle.includes('w')) x = Math.min(right - MIN_CROP, Math.max(0, x + dx))
  if (handle.includes('e')) w = Math.max(MIN_CROP, Math.min(1 - x, w + dx))
  if (handle.includes('n')) y = Math.min(bottom - MIN_CROP, Math.max(0, y + dy))
  if (handle.includes('s')) h = Math.max(MIN_CROP, Math.min(1 - y, h + dy))
  if (handle === 'n' || handle === 's') {
    const top = handle === 'n' ? y : crop.y
    return { x: crop.x, y: top, w: crop.w, h: handle === 'n' ? bottom - top : h }
  }
  if (handle === 'e' || handle === 'w') {
    const left = handle === 'w' ? x : crop.x
    return { x: left, y: crop.y, w: handle === 'w' ? right - left : w, h: crop.h }
  }
  const w2 = handle.includes('e') ? w : right - x
  const h2 = handle.includes('s') ? h : bottom - y
  return clampCrop({ x, y, w: w2, h: h2 })
}

export function clampBoxToCrop(box: RectBox, crop: CropRect): RectBox | null {
  const x = Math.max(box.x, crop.x)
  const y = Math.max(box.y, crop.y)
  const right = Math.min(box.x + box.w, crop.x + crop.w)
  const bottom = Math.min(box.y + box.h, crop.y + crop.h)
  const w = right - x
  const h = bottom - y
  if (w < 0.015 || h < 0.015) return null
  return { x, y, w, h, color: box.color }
}

export function cropSourceRect(sourceWidth: number, sourceHeight: number, crop: CropRect): { sx: number; sy: number; sw: number; sh: number } {
  const c = clampCrop(crop)
  const sx = Math.max(0, Math.min(sourceWidth - 1, Math.round(c.x * sourceWidth)))
  const sy = Math.max(0, Math.min(sourceHeight - 1, Math.round(c.y * sourceHeight)))
  const sw = Math.max(1, Math.min(sourceWidth - sx, Math.round(c.w * sourceWidth)))
  const sh = Math.max(1, Math.min(sourceHeight - sy, Math.round(c.h * sourceHeight)))
  return { sx, sy, sw, sh }
}

export function pickBackgroundColor(values: readonly string[], isLight: boolean): string {
  for (const v of values) {
    const t = v.trim()
    if (!t || t === 'transparent') continue
    const norm = t.replace(/\s+/g, '')
    if (norm === 'rgba(0,0,0,0)' || norm === 'rgba(0,0,0,0.0)') continue
    return t
  }
  return isLight ? '#ffffff' : '#111111'
}

export function resolveScreenshotBackground(rootEl?: Element | null): string {
  try {
    const root = rootEl ?? document.getElementById('root')
    const isLight =
      document.documentElement.dataset.theme === 'light' ||
      window.matchMedia('(prefers-color-scheme: light)').matches
    return pickBackgroundColor(
      [
        root ? getComputedStyle(root).backgroundColor : '',
        getComputedStyle(document.body).backgroundColor,
        getComputedStyle(document.documentElement).backgroundColor,
        getComputedStyle(document.documentElement).getPropertyValue('--bg').trim(),
      ],
      isLight,
    )
  } catch {
    return '#ffffff'
  }
}

export async function captureViewportCanvas(): Promise<HTMLCanvasElement> {
  const { domToCanvas } = await preloadScreenshot()
  const width = window.innerWidth
  const height = window.innerHeight
  const vh = height
  const scale = Math.min(window.devicePixelRatio || 1, 1.5)
  const target = document.getElementById('root') ?? document.body
  const bg = resolveScreenshotBackground(target)
  const hollowParents = new WeakSet<Element>()
  const skipNodes = new WeakSet<Element>()
  const restore: { el: HTMLElement; height: string }[] = []

  const msgs = Array.from(document.querySelectorAll<HTMLElement>('.msg'))
  const msgRects = msgs.map((el) => ({ el, r: el.getBoundingClientRect() }))
  for (const side of document.querySelectorAll<HTMLElement>(
    `[${SCREENSHOT_OVERLAY_ATTR}], .shelf, .sidebar, [aria-hidden="true"]`,
  )) {
    if (side.hasAttribute(SCREENSHOT_OVERLAY_ATTR)) {
      skipNodes.add(side)
      continue
    }
    const r = side.getBoundingClientRect()
    const offscreen = r.bottom < -32 || r.top > vh + 32 || r.width === 0 || r.height === 0
    if (side.classList.contains('shelf') || side.classList.contains('sidebar')) {
      if (offscreen || getComputedStyle(side).display === 'none') skipNodes.add(side)
    } else if (offscreen) {
      skipNodes.add(side)
    }
  }
  for (const { el, r } of msgRects) {
    if (r.bottom < -32 || r.top > vh + 32) {
      restore.push({ el, height: el.style.height })
      el.style.height = `${r.height}px`
      hollowParents.add(el)
    }
  }

  try {
    return await domToCanvas(target, {
      width,
      height,
      scale,
      font: false,
      fetch: { bypassingCache: false },
      backgroundColor: bg,
      filter: (node) => {
        if (!(node instanceof Element)) return true
        if (node.hasAttribute(SCREENSHOT_OVERLAY_ATTR) || skipNodes.has(node)) return false
        if (node.parentElement && hollowParents.has(node.parentElement)) return false
        return true
      },
    })
  } finally {
    for (const { el, height: h } of restore) el.style.height = h
  }
}

export async function renderAnnotatedScreenshot(
  source: HTMLCanvasElement,
  boxes: readonly RectBox[],
  cropRect: CropRect = FULL_CROP,
): Promise<File> {
  const { sx, sy, sw, sh } = cropSourceRect(source.width, source.height, cropRect)
  const out = document.createElement('canvas')
  out.width = sw
  out.height = sh
  const ctx = out.getContext('2d')
  if (!ctx) throw new Error('canvas_2d_unavailable')

  ctx.fillStyle = resolveScreenshotBackground()
  ctx.fillRect(0, 0, out.width, out.height)
  ctx.drawImage(source, sx, sy, sw, sh, 0, 0, sw, sh)
  const lineWidth = Math.max(3, Math.round(Math.min(out.width, out.height) * 0.009))
  for (const box of boxes) {
    const rx = Math.round(box.x * source.width) - sx
    const ry = Math.round(box.y * source.height) - sy
    const rw = Math.round(box.w * source.width)
    const rh = Math.round(box.h * source.height)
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
      'image/jpeg',
      0.9,
    )
  })
  return new File([blob], screenshotFileName(), { type: 'image/jpeg' })
}
