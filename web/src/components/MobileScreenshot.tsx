import { useCallback, useEffect, useRef, useState } from 'react'
import type { PointerEvent as ReactPointerEvent } from 'react'
import { PHONE_QUERY, useMediaQuery } from '../hooks/useMediaQuery'
import { useT } from '../lib/i18n'
import {
  captureViewportCanvas,
  createQuadTapDetector,
  normalizeRect,
  renderAnnotatedScreenshot,
} from '../lib/mobileScreenshot'
import type { RectBox } from '../lib/mobileScreenshot'
import { MAX_BYTES, SHELF_MAX, useShelf } from '../store/shelf'
import { useStore } from '../store/store'
import { formatSize } from './attachmentsHelpers'
import './mobileScreenshot.css'

const COARSE_QUERY = '(pointer: coarse)'

const COLOR_VALUES = ['#ff3b30', '#ffcc00', '#0a84ff'] as const

interface DraftDrag {
  pointerId: number
  startX: number
  startY: number
  endX: number
  endY: number
}

export interface MobileScreenshotProps {
  capture?: () => Promise<HTMLCanvasElement>
  render?: (source: HTMLCanvasElement, boxes: readonly RectBox[]) => Promise<File>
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
  const [shot, setShot] = useState<{ canvas: HTMLCanvasElement; previewUrl: string } | null>(null)
  const [boxes, setBoxes] = useState<RectBox[]>([])
  const [draft, setDraft] = useState<DraftDrag | null>(null)
  const [color, setColor] = useState<string>(COLOR_VALUES[0])

  const busyRef = useRef(false)
  const openRef = useRef(false)
  const draftRef = useRef<DraftDrag | null>(null)
  const stageRef = useRef<HTMLDivElement | null>(null)

  useEffect(() => {
    openRef.current = shot !== null
  }, [shot])

  const triggerCapture = useCallback(async () => {
    if (busyRef.current || openRef.current) return
    busyRef.current = true
    setCapturing(true)
    try {
      const canvas = await capture()
      const previewUrl = canvas.toDataURL('image/png')
      setBoxes([])
      draftRef.current = null
      setDraft(null)
      setShot({ canvas, previewUrl })
    } catch {
      notify('error', t('截圖失敗，請再試一次'))
    } finally {
      busyRef.current = false
      setCapturing(false)
    }
  }, [capture, notify, t])

  useEffect(() => {
    if (!enabled) return
    const detector = createQuadTapDetector({
      onTrigger: () => {
        void triggerCapture()
      },
    })
    const onDown = (e: PointerEvent) => {
      if (openRef.current || busyRef.current) return
      detector.onPointerDown({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        isPrimary: e.isPrimary,
        target: e.target,
      })
    }
    const onMove = (e: PointerEvent) => {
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
      detector.onPointerUp({
        x: e.clientX,
        y: e.clientY,
        pointerId: e.pointerId,
        isPrimary: e.isPrimary,
        target: e.target,
      })
    }
    const onCancel = () => detector.onPointerCancel()
    window.addEventListener('pointerdown', onDown, true)
    window.addEventListener('pointermove', onMove, true)
    window.addEventListener('pointerup', onUp, true)
    window.addEventListener('pointercancel', onCancel, true)
    return () => {
      detector.reset()
      window.removeEventListener('pointerdown', onDown, true)
      window.removeEventListener('pointermove', onMove, true)
      window.removeEventListener('pointerup', onUp, true)
      window.removeEventListener('pointercancel', onCancel, true)
    }
  }, [enabled, triggerCapture])

  useEffect(() => {
    if (!shot) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        setShot(null)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [shot])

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
    const pt = toNormalized(e.clientX, e.clientY)
    if (!pt) return
    const next: DraftDrag = { pointerId: e.pointerId, startX: pt.x, startY: pt.y, endX: pt.x, endY: pt.y }
    draftRef.current = next
    setDraft(next)
    try {
      e.currentTarget.setPointerCapture?.(e.pointerId)
    } catch {}
  }

  const onStageMove = (e: ReactPointerEvent<HTMLDivElement>) => {
    const cur = draftRef.current
    if (!cur || cur.pointerId !== e.pointerId) return
    const pt = toNormalized(e.clientX, e.clientY)
    if (!pt) return
    const next: DraftDrag = { ...cur, endX: pt.x, endY: pt.y }
    draftRef.current = next
    setDraft(next)
  }

  const onStageUp = (e: ReactPointerEvent<HTMLDivElement>) => {
    const cur = draftRef.current
    if (!cur || cur.pointerId !== e.pointerId) return
    const pt = toNormalized(e.clientX, e.clientY)
    const endX = pt ? pt.x : cur.endX
    const endY = pt ? pt.y : cur.endY
    draftRef.current = null
    setDraft(null)
    const box = normalizeRect(cur.startX, cur.startY, endX, endY, color)
    if (box) setBoxes((prev) => [...prev, box])
  }

  const onSave = async () => {
    if (!shot || saving) return
    setSaving(true)
    try {
      const file = await render(shot.canvas, boxes)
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

  const draftBox = draft
    ? normalizeRect(draft.startX, draft.startY, draft.endX, draft.endY, color)
    : null

  return (
    <div
      className="mshot-overlay"
      data-screenshot-overlay="1"
      role="dialog"
      aria-modal="true"
      aria-label={t('螢幕截圖標記')}
    >
      <div className="mshot-top">
        <span className="mshot-hint">{t('拖曳畫面畫框標記')}</span>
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
            setDraft(null)
          }}
        >
          <img className="mshot-img" src={shot.previewUrl} alt={t('截圖預覽')} draggable={false} />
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
        <button type="button" className="mshot-btn" onClick={() => setShot(null)} disabled={saving}>
          {t('取消')}
        </button>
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
        <button type="button" className="mshot-btn primary" onClick={() => void onSave()} disabled={saving}>
          {saving ? t('處理中…') : t('放進暫存區')}
        </button>
      </div>
    </div>
  )
}
