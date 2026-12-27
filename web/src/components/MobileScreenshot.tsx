import { useCallback, useEffect, useRef, useState } from 'react'
import type { PointerEvent as ReactPointerEvent } from 'react'
import { PHONE_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import { useDialogFocus } from '../hooks/useDialogFocus'
import { useT } from '../lib/i18n'
import {
  FULL_CROP,
  SCREENSHOT_OVERLAY_ATTR,
  applyCropDrag,
  captureViewportCanvas,
  clampBoxToCrop,
  createQuadTapDetector,
  createTwoFingerTapDetector,
  normalizeRect,
  renderAnnotatedScreenshot,
} from '../lib/mobileScreenshot'
import type { CropHandle, CropRect, RectBox } from '../lib/mobileScreenshot'
import { MAX_BYTES, SHELF_MAX, useShelf } from '../store/shelf'
import { useStore } from '../store/store'
import { formatSize } from './attachmentsHelpers'
import './mobileScreenshot.css'

const COARSE_QUERY = '(pointer: coarse)'

const COLOR_VALUES = ['#ff3b30', '#ffcc00', '#0a84ff'] as const

const HANDLE_HIT_PX = 44

interface DraftDrag {
  pointerId: number
  startX: number
  startY: number
  endX: number
  endY: number
}

interface CropDrag {
  pointerId: number
  handle: CropHandle
  startX: number
  startY: number
  startCrop: CropRect
}

export interface MobileScreenshotProps {
  capture?: () => Promise<HTMLCanvasElement>
  render?: (source: HTMLCanvasElement, boxes: readonly RectBox[], cropRect: CropRect) => Promise<File>
}

function cropHandleAt(pt: { x: number; y: number }, crop: CropRect, rectWidth: number, rectHeight: number): CropHandle | null {
  if (rectWidth <= 0 || rectHeight <= 0) return null
  const px = pt.x * rectWidth
  const py = pt.y * rectHeight
  const left = crop.x * rectWidth
  const right = (crop.x + crop.w) * rectWidth
  const top = crop.y * rectHeight
  const bottom = (crop.y + crop.h) * rectHeight
  const near = (v: number, edge: number) => Math.abs(v - edge) <= HANDLE_HIT_PX / 2
  const nearX = (edge: number) => near(px, edge)
  const nearY = (edge: number) => near(py, edge)
  if (nearX(left) && nearY(top)) return 'nw'
  if (nearX(right) && nearY(top)) return 'ne'
  if (nearX(left) && nearY(bottom)) return 'sw'
  if (nearX(right) && nearY(bottom)) return 'se'
  if (crop.w * rectWidth >= 80) {
    if (px >= left - 4 && px <= right + 4 && nearY(top)) return 'n'
    if (px >= left - 4 && px <= right + 4 && nearY(bottom)) return 's'
  }
  if (crop.h * rectHeight >= 80) {
    if (py >= top - 4 && py <= bottom + 4 && nearX(left)) return 'w'
    if (py >= top - 4 && py <= bottom + 4 && nearX(right)) return 'e'
  }
  if (pt.x >= crop.x && pt.x <= crop.x + crop.w && pt.y >= crop.y && pt.y <= crop.y + crop.h) return 'move'
  return null
}

export function MobileScreenshot({
  capture = captureViewportCanvas,
  render = renderAnnotatedScreenshot,
}: MobileScreenshotProps = {}) {
  const t = useT()
  const isPhone = useMediaQuery(PHONE_QUERY)
  const isCoarse = useMediaQuery(COARSE_QUERY)
  const enabled = isPhone || isCoarse

  const addToShelf = useShelf((s) => s.add)
  const notify = useStore((s) => s.notify)

  const [capturing, setCapturing] = useState(false)
  const [saving, setSaving] = useState(false)
  const [shot, setShot] = useState<{ canvas: HTMLCanvasElement } | null>(null)
  const [boxes, setBoxes] = useState<RectBox[]>([])
  const [draft, setDraft] = useState<DraftDrag | null>(null)
  const [cropRect, setCropRect] = useState<CropRect>(FULL_CROP)
  const [mode, setMode] = useState<'box' | 'crop'>('crop')
  const [activeHandle, setActiveHandle] = useState<CropHandle | null>(null)
  const [stageSize, setStageSize] = useState({ w: 0, h: 0 })
  const [color, setColor] = useState<string>(COLOR_VALUES[0])

  const busyRef = useRef(false)
  const openRef = useRef(false)
  const resetDetectorsRef = useRef<(() => void) | null>(null)
  const draftRef = useRef<DraftDrag | null>(null)
  const cropDragRef = useRef<CropDrag | null>(null)
  const cropRectRef = useRef<CropRect>(FULL_CROP)
  const stageRef = useRef<HTMLDivElement | null>(null)
  const previewRef = useRef<HTMLCanvasElement | null>(null)
  const overlayRef = useRef<HTMLDivElement | null>(null)

  useDialogFocus(shot !== null, overlayRef)

  useEffect(() => {
    openRef.current = shot !== null
  }, [shot])

  useEffect(() => {
    const canvas = previewRef.current
    if (!canvas || !shot) return
    try {
      const ctx = canvas.getContext('2d')
      if (ctx) ctx.drawImage(shot.canvas, 0, 0)
    } catch {}
  }, [shot])

  const triggerCapture = useCallback(async () => {
    if (busyRef.current || openRef.current) return
    resetDetectorsRef.current?.()
    busyRef.current = true
    setCapturing(true)
    try {
      const canvas = await capture()
      setBoxes([])
      draftRef.current = null
      setDraft(null)
      cropDragRef.current = null
      cropRectRef.current = FULL_CROP
      setCropRect(FULL_CROP)
      setActiveHandle(null)
      setMode('crop')
      setShot({ canvas })
    } catch {
      notify('error', t('截圖失敗，請再試一次'))
    } finally {
      busyRef.current = false
      setCapturing(false)
    }
  }, [capture, notify, t])

  useEffect(() => {
    if (!enabled) return
    let swallowUntil = 0
    let dispatchingSyntheticCancel = false
    const detector = createQuadTapDetector({
      onTrigger: () => {
        void triggerCapture()
      },
    })
    const twoFinger = createTwoFingerTapDetector({
      onTrigger: () => {
        void triggerCapture()
      },
    })
    resetDetectorsRef.current = () => {
      detector.reset()
      twoFinger.reset()
    }
    const onDown = (e: PointerEvent) => {
      if (dispatchingSyntheticCancel) return
      swallowUntil = 0
      if (openRef.current || busyRef.current) return
      const res = twoFinger.onPointerDown({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        pointerType: e.pointerType,
        target: e.target,
      })
      if (res.engaged) {
        detector.reset()
        e.preventDefault()
        e.stopPropagation()
        if (res.firstTarget && typeof res.firstTarget.dispatchEvent === 'function' && res.firstPointerId !== undefined) {
          dispatchingSyntheticCancel = true
          try {
            res.firstTarget.dispatchEvent(
              new PointerEvent('pointercancel', {
                bubbles: true,
                pointerId: res.firstPointerId,
                isPrimary: true,
                pointerType: e.pointerType || 'touch',
              }),
            )
          } finally {
            dispatchingSyntheticCancel = false
          }
        }
        return
      }
      detector.onPointerDown({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        isPrimary: e.isPrimary,
        target: e.target,
      })
    }
    const onMove = (e: PointerEvent) => {
      twoFinger.onPointerMove({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        pointerType: e.pointerType,
        target: e.target,
      })
      detector.onPointerMove({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        isPrimary: e.isPrimary,
        target: e.target,
      })
    }
    const onUp = (e: PointerEvent) => {
      if (openRef.current || busyRef.current) return
      const res = twoFinger.onPointerUp({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        pointerType: e.pointerType,
        target: e.target,
      })
      if (res.triggered) swallowUntil = Date.now() + 450
      if (res.suppress || res.triggered) {
        e.preventDefault()
        e.stopPropagation()
        return
      }
      detector.onPointerUp({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        isPrimary: e.isPrimary,
        target: e.target,
      })
    }
    const onCancel = (e: PointerEvent) => {
      if (dispatchingSyntheticCancel) return
      twoFinger.onPointerCancel(e.pointerId)
      detector.onPointerCancel()
    }
    const onTouchEnd = (e: TouchEvent) => {
      if (Date.now() > swallowUntil) return
      const target = e.target instanceof Element ? e.target : null
      if (target?.closest(`[${SCREENSHOT_OVERLAY_ATTR}]`)) return
      e.preventDefault()
      e.stopPropagation()
    }
    const onSwallow = (e: MouseEvent) => {
      if (Date.now() > swallowUntil) return
      const target = e.target instanceof Element ? e.target : null
      if (target?.closest(`[${SCREENSHOT_OVERLAY_ATTR}]`)) return
      e.preventDefault()
      e.stopPropagation()
    }
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('pointermove', onMove, true)
    window.addEventListener('pointerup', onUp, true)
    window.addEventListener('pointercancel', onCancel, true)
    window.addEventListener('touchend', onTouchEnd, { capture: true, passive: false })
    window.addEventListener('mousedown', onSwallow, true)
    window.addEventListener('mouseup', onSwallow, true)
    window.addEventListener('click', onSwallow, true)
    return () => {
      resetDetectorsRef.current = null
      detector.reset()
      twoFinger.reset()
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('pointermove', onMove, true)
      window.removeEventListener('pointerup', onUp, true)
      window.removeEventListener('pointercancel', onCancel, true)
      window.removeEventListener('touchend', onTouchEnd, true)
      window.removeEventListener('mousedown', onSwallow, true)
      window.removeEventListener('mouseup', onSwallow, true)
      window.removeEventListener('click', onSwallow, true)
    }
  }, [enabled, triggerCapture])

  useEffect(() => {
    if (!shot && !capturing) return
    const stopOverlayBubble = (e: Event) => {
      const target = e.target instanceof Element ? e.target : null
      if (target?.closest(`[${SCREENSHOT_OVERLAY_ATTR}]`)) {
        e.stopPropagation()
      }
    }
    document.body.addEventListener('pointerdown', stopOverlayBubble)
    document.body.addEventListener('mousedown', stopOverlayBubble)
    document.body.addEventListener('click', stopOverlayBubble)
    return () => {
      document.body.removeEventListener('pointerdown', stopOverlayBubble)
      document.body.removeEventListener('mousedown', stopOverlayBubble)
      document.body.removeEventListener('click', stopOverlayBubble)
    }
  }, [shot, capturing])

  useEffect(() => {
    if (!shot) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        setShot(null)
      }
    }
    window.addEventListener('keydown', onKey, true)
    return () => window.removeEventListener('keydown', onKey, true)
  }, [shot])

  const measureStage = useCallback(() => {
    const el = stageRef.current
    if (!el) return
    const rect = el.getBoundingClientRect()
    if (rect.width > 0 && rect.height > 0) {
      setStageSize((prev) => (prev.w === rect.width && prev.h === rect.height ? prev : { w: rect.width, h: rect.height }))
    }
  }, [])

  useEffect(() => {
    if (!shot) return
    measureStage()
    window.addEventListener('resize', measureStage)
    return () => window.removeEventListener('resize', measureStage)
  }, [shot, measureStage])

  const toNormalized = (clientX: number, clientY: number): { x: number; y: number } | null => {
    const el = stageRef.current
    if (!el) return null
    const rect = el.getBoundingClientRect()
    if (rect.width <= 0 || rect.height <= 0) return null
    return {
      x: (clientX - rect.left) / rect.width,
      y: (clientY - rect.top) / rect.height,
    }
  }

  const onStageDown = (e: ReactPointerEvent<HTMLDivElement>) => {
    if (!e.isPrimary) return
    const el = stageRef.current
    const pt = toNormalized(e.clientX, e.clientY)
    if (!el || !pt) return
    if (mode === 'crop') {
      const rect = el.getBoundingClientRect()
      if (rect.width > 0 && rect.height > 0) {
        setStageSize((prev) => (prev.w === rect.width && prev.h === rect.height ? prev : { w: rect.width, h: rect.height }))
      }
      const handle = cropHandleAt(pt, cropRectRef.current, rect.width, rect.height)
      if (!handle) return
      const next: CropDrag = { pointerId: e.pointerId, handle, startX: pt.x, startY: pt.y, startCrop: cropRectRef.current }
      cropDragRef.current = next
      setActiveHandle(handle)
      try {
        e.currentTarget.setPointerCapture?.(e.pointerId)
      } catch {}
      return
    }
    const next: DraftDrag = { pointerId: e.pointerId, startX: pt.x, startY: pt.y, endX: pt.x, endY: pt.y }
    draftRef.current = next
    setDraft(next)
    try {
      e.currentTarget.setPointerCapture?.(e.pointerId)
    } catch {}
  }

  const onStageMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const pt = toNormalized(e.clientX, e.clientY)
    if (!pt) return
    if (mode === 'crop') {
      const cur = cropDragRef.current
      if (!cur || cur.pointerId !== e.pointerId) return
      const next = applyCropDrag(cur.startCrop, cur.handle, { x: cur.startX, y: cur.startY }, pt)
      cropRectRef.current = next
      setCropRect(next)
      return
    }
    const cur = draftRef.current
    if (!cur || cur.pointerId !== e.pointerId) return
    const next: DraftDrag = { ...cur, endX: pt.x, endY: pt.y }
    draftRef.current = next
    setDraft(next)
  }

  const onStageUp = (e: ReactPointerEvent<HTMLDivElement>) => {
    const pt = toNormalized(e.clientX, e.clientY)
    if (mode === 'crop') {
      const cur = cropDragRef.current
      if (!cur || cur.pointerId !== e.pointerId) return
      cropDragRef.current = null
      setActiveHandle(null)
      if (pt) {
        const next = applyCropDrag(cur.startCrop, cur.handle, { x: cur.startX, y: cur.startY }, pt)
        cropRectRef.current = next
        setCropRect(next)
      }
      return
    }
    const cur = draftRef.current
    if (!cur || cur.pointerId !== e.pointerId) return
    const endX = pt ? pt.x : cur.endX
    const endY = pt ? pt.y : cur.endY
    draftRef.current = null
    setDraft(null)
    const raw = normalizeRect(cur.startX, cur.startY, endX, endY, color)
    const box = raw ? clampBoxToCrop(raw, cropRectRef.current) : null
    if (box) setBoxes((prev) => [...prev, box])
  }

  const onSave = async () => {
    if (!shot || saving) return
    setSaving(true)
    try {
      const file = await render(shot.canvas, boxes, cropRect)
      const res = addToShelf([file])
      if (res.tooBig.length > 0) {
        notify(
          'error',
          t('「{name}」超過 {max} 上限，沒有放進暫存區。', {
            name: res.tooBig[0],
            max: formatSize(MAX_BYTES),
          }),
        )
      } else if (res.overflow > 0) {
        notify(
          'error',
          t('暫存區最多 {max} 張，有 {overflow} 張沒放進去。', {
            max: SHELF_MAX,
            overflow: res.overflow,
          }),
        )
      } else {
        notify('info', t('已將截圖放進檔案暫存區'))
        if (res.added > 0) window.dispatchEvent(new Event('am:shelf-open'))
        setShot(null)
      }
    } catch {
      notify('error', t('儲存截圖失敗，請再試一次'))
    } finally {
      setSaving(false)
    }
  }

  if (!enabled) return null

  if (capturing) {
    return (
      <div className="mshot-capturing" data-screenshot-overlay="1" role="status">
        {t('截圖中…')}
      </div>
    )
  }

  if (!shot) return null

  const rawDraft = draft ? normalizeRect(draft.startX, draft.startY, draft.endX, draft.endY, color) : null
  const draftBox = rawDraft ? clampBoxToCrop(rawDraft, cropRect) : null

  const cropRight = cropRect.x + cropRect.w
  const cropBottom = cropRect.y + cropRect.h
  const isFullCrop = cropRect.x === 0 && cropRect.y === 0 && cropRect.w === 1 && cropRect.h === 1

  const showNS = stageSize.w === 0 || cropRect.w * stageSize.w >= 80
  const showEW = stageSize.h === 0 || cropRect.h * stageSize.h >= 80
  const allHandles: { id: CropHandle; className: string; style: Record<string, string> }[] = [
    { id: 'nw', className: 'mshot-handle nw', style: { left: `${cropRect.x * 100}%`, top: `${cropRect.y * 100}%` } },
    { id: 'n', className: 'mshot-handle n', style: { left: `${(cropRect.x + cropRect.w / 2) * 100}%`, top: `${cropRect.y * 100}%` } },
    { id: 'ne', className: 'mshot-handle ne', style: { left: `${cropRight * 100}%`, top: `${cropRect.y * 100}%` } },
    { id: 'e', className: 'mshot-handle e', style: { left: `${cropRight * 100}%`, top: `${(cropRect.y + cropRect.h / 2) * 100}%` } },
    { id: 'se', className: 'mshot-handle se', style: { left: `${cropRight * 100}%`, top: `${cropBottom * 100}%` } },
    { id: 's', className: 'mshot-handle s', style: { left: `${(cropRect.x + cropRect.w / 2) * 100}%`, top: `${cropBottom * 100}%` } },
    { id: 'sw', className: 'mshot-handle sw', style: { left: `${cropRect.x * 100}%`, top: `${cropBottom * 100}%` } },
    { id: 'w', className: 'mshot-handle w', style: { left: `${cropRect.x * 100}%`, top: `${(cropRect.y + cropRect.h / 2) * 100}%` } },
  ]
  const handles = allHandles.filter((h) => (h.id === 'n' || h.id === 's' ? showNS : h.id === 'e' || h.id === 'w' ? showEW : true))

  return (
    <div
      ref={overlayRef}
      className="mshot-overlay"
      data-screenshot-overlay="1"
      role="dialog"
      aria-modal="true"
      aria-label={t('螢幕截圖標記')}
    >
      <div className="mshot-top">
        <button type="button" className="mshot-btn" onClick={() => setShot(null)} disabled={saving}>
          {t('取消')}
        </button>
        <span className="mshot-hint">{mode === 'crop' ? t('拖曳邊角裁切') : t('拖曳畫面畫框標記')}</span>
        <button type="button" className="mshot-btn primary" onClick={() => void onSave()} disabled={saving}>
          {saving ? t('處理中…') : t('放進暫存區')}
        </button>
      </div>

      <div className="mshot-canvas-wrap">
        <div
          ref={stageRef}
          className="mshot-stage"
          onPointerDown={onStageDown}
          onPointerMove={onStageMove}
          onPointerUp={onStageUp}
          onPointerCancel={() => {
            draftRef.current = null
            cropDragRef.current = null
            setActiveHandle(null)
            setDraft(null)
          }}
        >
          <canvas
            ref={previewRef}
            className="mshot-img"
            width={shot.canvas.width}
            height={shot.canvas.height}
            aria-label={t('截圖預覽')}
          />
          {!isFullCrop ? (
            <>
              <div className="mshot-scrim" style={{ left: 0, top: 0, width: '100%', height: `${cropRect.y * 100}%` }} />
              <div
                className="mshot-scrim"
                style={{ left: 0, top: `${cropBottom * 100}%`, width: '100%', height: `${(1 - cropBottom) * 100}%` }}
              />
              <div
                className="mshot-scrim"
                style={{ left: 0, top: `${cropRect.y * 100}%`, width: `${cropRect.x * 100}%`, height: `${cropRect.h * 100}%` }}
              />
              <div
                className="mshot-scrim"
                style={{ left: `${cropRight * 100}%`, top: `${cropRect.y * 100}%`, width: `${(1 - cropRight) * 100}%`, height: `${cropRect.h * 100}%` }}
              />
            </>
          ) : null}
          {mode === 'crop' || !isFullCrop ? (
            <div
              className="mshot-crop-frame"
              style={{
                left: `${cropRect.x * 100}%`,
                top: `${cropRect.y * 100}%`,
                width: `${cropRect.w * 100}%`,
                height: `${cropRect.h * 100}%`,
              }}
            />
          ) : null}
          {mode === 'crop'
            ? handles.map((h) => (
                <div
                  key={h.id}
                  className={`${h.className}${activeHandle === h.id ? ' active' : ''}`}
                  data-crop-handle={h.id}
                  style={h.style}
                  aria-hidden="true"
                />
              ))
            : null}
          <svg className="mshot-svg" viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
            {boxes.map((b, i) => (
              <rect
                key={i}
                className="mshot-rect"
                x={b.x * 100}
                y={b.y * 100}
                width={b.w * 100}
                height={b.h * 100}
                stroke={b.color}
              />
            ))}
            {draftBox ? (
              <rect
                className="mshot-rect draft"
                x={draftBox.x * 100}
                y={draftBox.y * 100}
                width={draftBox.w * 100}
                height={draftBox.h * 100}
                stroke={draftBox.color}
              />
            ) : null}
          </svg>
        </div>
      </div>

      <div className="mshot-bar">
        <div className="mshot-modes" role="group" aria-label={t('螢幕截圖標記')}>
          <button
            type="button"
            className={`mshot-btn mshot-mode${mode === 'crop' ? ' active' : ''}`}
            aria-pressed={mode === 'crop'}
            onClick={() => setMode('crop')}
            disabled={saving}
          >
            {t('裁切')}
          </button>
          <button
            type="button"
            className={`mshot-btn mshot-mode${mode === 'box' ? ' active' : ''}`}
            aria-pressed={mode === 'box'}
            onClick={() => setMode('box')}
            disabled={saving}
          >
            {t('畫框')}
          </button>
        </div>
        {mode === 'box' ? (
          <>
            <div className="mshot-colors" role="radiogroup" aria-label={t('框線顏色')}>
              {COLOR_VALUES.map((c) => {
                const label = c === '#ff3b30' ? t('紅色框線') : c === '#ffcc00' ? t('黃色框線') : t('藍色框線')
                return (
                  <button
                    key={c}
                    type="button"
                    className={`mshot-color${color === c ? ' active' : ''}`}
                    style={{ background: c }}
                    aria-label={label}
                    aria-checked={color === c}
                    role="radio"
                    onClick={() => setColor(c)}
                  />
                )
              })}
            </div>
            <div className="mshot-bar-mid">
              <button
                type="button"
                className="mshot-btn"
                disabled={boxes.length === 0 || saving}
                onClick={() => setBoxes((prev) => prev.slice(0, -1))}
              >
                {t('復原')}
              </button>
              <button
                type="button"
                className="mshot-btn"
                disabled={boxes.length === 0 || saving}
                onClick={() => setBoxes([])}
              >
                {t('清除')}
              </button>
            </div>
          </>
        ) : (
          <button
            type="button"
            className="mshot-btn"
            disabled={saving || isFullCrop}
            onClick={() => {
              cropRectRef.current = FULL_CROP
              setCropRect(FULL_CROP)
            }}
          >
            {t('重設裁切')}
          </button>
        )}
      </div>
    </div>
  )
}
