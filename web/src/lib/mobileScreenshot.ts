import { renderViewport, SCREENSHOT_OVERLAY_ATTR } from './viewportCanvas'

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
const DEFAULT_TWO_FINGER_SYNC_MS = 150
const DEFAULT_TWO_FINGER_DURATION_MS = 350
const DEFAULT_TWO_FINGER_MOVE_PX = 12
const DEFAULT_STALE_POINTER_MS = 2000

export { SCREENSHOT_OVERLAY_ATTR }

export function isTwoFingerExcludedTarget(target: EventTarget | null | undefined): boolean {
  if (!target || typeof (target as Element).closest !== 'function') return false
  return Boolean((target as Element).closest(`[${SCREENSHOT_OVERLAY_ATTR}], .image-viewer`))
}

export interface TwoFingerTapOptions {
  maxSyncMs?: number
  maxDurationMs?: number
  maxMovePx?: number
  stalePointerMs?: number
  now?: () => number
  onTrigger: () => void
}

export interface TwoFingerPoint {
  x: number
  y: number
  pointerId: number
  pointerType?: string
  target?: EventTarget | null
}

export interface TwoFingerDownResult {
  engaged: boolean
  firstTarget?: EventTarget | null
  firstPointerId?: number
}

export interface TwoFingerUpResult {
  suppress: boolean
  triggered: boolean
}

export interface TwoFingerTapDetector {
  onPointerDown: (point: TwoFingerPoint) => TwoFingerDownResult
  onPointerMove: (point: TwoFingerPoint) => void
  onPointerUp: (point: TwoFingerPoint) => TwoFingerUpResult
  onPointerCancel: (pointerId?: number) => void
  isEngaged: () => boolean
  reset: () => void
}

export function createTwoFingerTapDetector(options: TwoFingerTapOptions): TwoFingerTapDetector {
  const maxSyncMs = options.maxSyncMs ?? DEFAULT_TWO_FINGER_SYNC_MS
  const maxDurationMs = options.maxDurationMs ?? DEFAULT_TWO_FINGER_DURATION_MS
  const maxMovePx = options.maxMovePx ?? DEFAULT_TWO_FINGER_MOVE_PX
  const stalePointerMs = options.stalePointerMs ?? DEFAULT_STALE_POINTER_MS
  const now = options.now ?? (() => Date.now())

  const active = new Map<number, { x: number; y: number; target: EventTarget | null; downAt: number }>()
  const seenIds = new Set<number>()
  let firstDownAt = 0
  let maxConcurrent = 0
  let engaged = false
  let invalid = false

  const reset = () => {
    active.clear()
    seenIds.clear()
    firstDownAt = 0
    maxConcurrent = 0
    engaged = false
    invalid = false
  }

  const onPointerDown = (point: TwoFingerPoint): TwoFingerDownResult => {
    if (point.pointerType !== undefined && point.pointerType !== 'touch') {
      return { engaged: false }
    }
    const t = now()
    for (const [id, entry] of active) {
      if (t - entry.downAt > stalePointerMs) {
        active.delete(id)
      }
    }
    if (active.size === 0) {
      reset()
      firstDownAt = t
    }
    seenIds.add(point.pointerId)
    active.set(point.pointerId, { x: point.x, y: point.y, target: point.target ?? null, downAt: t })
    if (active.size > maxConcurrent) maxConcurrent = active.size

    if (isTwoFingerExcludedTarget(point.target) || seenIds.size > 2) {
      invalid = true
      engaged = false
      return { engaged: false }
    }

    if (active.size === 2 && !invalid) {
      if (t - firstDownAt > maxSyncMs) {
        invalid = true
        engaged = false
        return { engaged: false }
      }
      engaged = true
      for (const [id, entry] of active) {
        if (id !== point.pointerId) {
          return { engaged: true, firstTarget: entry.target, firstPointerId: id }
        }
      }
      return { engaged: true }
    }

    return { engaged: false }
  }

  const onPointerMove = (point: TwoFingerPoint) => {
    const entry = active.get(point.pointerId)
    if (!entry) return
    if (Math.hypot(point.x - entry.x, point.y - entry.y) > maxMovePx) {
      invalid = true
      engaged = false
    }
  }

  const onPointerUp = (point: TwoFingerPoint): TwoFingerUpResult => {
    const entry = active.get(point.pointerId)
    if (!entry) return { suppress: false, triggered: false }
    const t = now()
    const moved = Math.hypot(point.x - entry.x, point.y - entry.y) > maxMovePx
    const tooSlow = t - firstDownAt > maxDurationMs
    const wasEngaged = engaged
    if (moved || tooSlow) {
      invalid = true
      engaged = false
    }
    active.delete(point.pointerId)
    const suppress = wasEngaged && !invalid
    let triggered = false
    if (active.size === 0) {
      if (!invalid && wasEngaged && seenIds.size === 2 && maxConcurrent === 2 && !tooSlow) {
        triggered = true
      }
      reset()
      if (triggered) options.onTrigger()
    }
    return { suppress, triggered }
  }

  const onPointerCancel = (pointerId?: number) => {
    invalid = true
    engaged = false
    if (pointerId === undefined) {
      reset()
      return
    }
    active.delete(pointerId)
    if (active.size === 0) reset()
  }

  const isEngaged = () => engaged && !invalid

  return { onPointerDown, onPointerMove, onPointerUp, onPointerCancel, isEngaged, reset }
}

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
  await new Promise<void>((resolve) => requestAnimationFrame(() => requestAnimationFrame(() => resolve())))
  return renderViewport(resolveScreenshotBackground())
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
