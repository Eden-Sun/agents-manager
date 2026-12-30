import { useEffect, useLayoutEffect, useRef, useState, type PointerEvent, type ReactNode } from 'react'
import { useT } from '../lib/i18n'
import { DESKTOP_POINTER_QUERY, useMediaQuery } from '../hooks/useMediaQuery'

interface Props {
  className: string
  icon: ReactNode
  meeting?: boolean
  bar?: boolean
  disabled?: boolean
  onConfirm: () => void
  'data-k'?: string
}

type Track = {
  left: number
  top: number
  width: number
  height: number
  mode: 'drag' | 'hint' | 'return' | 'keyboard'
}

function suppressClicksBriefly() {
  const block = (e: MouseEvent) => {
    e.preventDefault()
    e.stopPropagation()
  }
  window.addEventListener('click', block, true)
  setTimeout(() => window.removeEventListener('click', block, true), 500)
}

function suppressReleaseClick() {
  const host = window
  const clear = () => {
    host.removeEventListener('click', block, true)
    host.removeEventListener('pointerdown', clear, true)
    host.document.removeEventListener('visibilitychange', clear)
    clearTimeout(timer)
  }
  const block = (e: MouseEvent) => {
    clear()
    if (e.detail === 0) return
    e.preventDefault()
    e.stopPropagation()
  }
  const timer = setTimeout(clear, 400)
  host.addEventListener('click', block, true)
  host.addEventListener('pointerdown', clear, true)
  host.document.addEventListener('visibilitychange', clear)
}

export function SlideToEnd({ className, icon, meeting, bar, disabled, onConfirm, ...attrs }: Props) {
  const t = useT()
  const desktop = useMediaQuery(DESKTOP_POINTER_QUERY)
  const label = desktop
    ? (meeting ? t('離開') : t('掛斷'))
    : (meeting ? t('滑動離開') : t('滑動掛斷'))
  const [leftward, setLeftward] = useState(false)
  const hint = meeting ? t('滑到底離開') : leftward ? t('向左滑到底掛斷') : t('滑到底掛斷')
  const confirm = meeting ? t('確定離開') : t('確定掛斷')
  const button = useRef<HTMLButtonElement>(null)
  const drag = useRef<{ id: number; x: number; y: number; top: number; bottom: number; travel: number; moved: boolean } | null>(null)
  const [track, setTrack] = useState<Track | null>(null)
  const [distance, setDistance] = useState(0)

  useLayoutEffect(() => {
    if (!bar || meeting) return
    const el = button.current!
    const measure = () => {
      const barRect = el.closest('.vc-bar')?.getBoundingClientRect()
      const rightEdge = barRect && barRect.width > 0 ? Math.min(window.innerWidth, barRect.right) : window.innerWidth
      setLeftward(rightEdge - el.getBoundingClientRect().left < 160)
    }
    measure()
    const observer = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(measure)
    observer?.observe(el.closest('.vc-bar') ?? el)
    window.addEventListener('resize', measure)
    return () => {
      window.removeEventListener('resize', measure)
      observer?.disconnect()
    }
  }, [bar, meeting])

  function open(mode: Track['mode']) {
    const el = button.current!
    const rect = el.getBoundingClientRect()
    const row = el.parentElement!.getBoundingClientRect()
    const barRect = bar ? el.closest('.vc-bar')?.getBoundingClientRect() : null
    const leftEdge = barRect && barRect.width > 0 ? Math.max(0, barRect.left) : 0
    const rightEdge = barRect && barRect.width > 0 ? Math.min(window.innerWidth, barRect.right) : window.innerWidth
    const width = bar ? Math.min(160, leftward ? rect.right - leftEdge : rightEdge - rect.left) : row.right - rect.left
    const startX = leftward ? rect.right - width : rect.left
    setTrack({ mode, left: startX - row.left, top: rect.top - row.top - el.parentElement!.clientTop, width, height: rect.height })
    setDistance(0)
    return { top: rect.top, bottom: rect.top + rect.height, travel: Math.max(1, width - rect.height) }
  }

  function cancel() {
    drag.current = null
    setDistance(0)
    setTrack(prev => prev?.mode === 'drag' ? { ...prev, mode: 'return' } : null)
  }

  if ((disabled || desktop) && track) setTrack(null)

  useEffect(() => {
    if (!track) {
      drag.current = null
      return
    }
    const other = (e: globalThis.PointerEvent) => {
      if (drag.current && e.pointerId !== drag.current.id) {
        button.current?.setPointerCapture?.(e.pointerId)
        cancel()
      } else if (!drag.current && !button.current?.contains(e.target as Node) &&
        !(e.target instanceof Element && e.target.closest('.slide-track'))) {
        cancel()
      }
    }
    const escape = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return
      e.preventDefault()
      e.stopPropagation()
      cancel()
      button.current?.focus()
    }
    const timer = track.mode === 'hint' || track.mode === 'return'
      ? setTimeout(() => setTrack(null), track.mode === 'hint' ? 2000 : 200)
      : undefined
    window.addEventListener('pointerdown', other, true)
    window.addEventListener('keydown', escape, true)
    document.addEventListener('visibilitychange', cancel)
    window.addEventListener('blur', cancel)
    return () => {
      clearTimeout(timer)
      window.removeEventListener('pointerdown', other, true)
      window.removeEventListener('keydown', escape, true)
      document.removeEventListener('visibilitychange', cancel)
      window.removeEventListener('blur', cancel)
    }
  }, [track])

  function start(e: PointerEvent<HTMLElement>) {
    if (disabled || desktop || e.button !== 0 || (!e.isPrimary && e.pointerType === 'touch')) return
    if (track?.mode === 'hint') {
      const rect = button.current!.getBoundingClientRect()
      if (e.clientX < rect.left || e.clientX > rect.right) return
    }
    e.preventDefault()
    button.current!.setPointerCapture?.(e.pointerId)
    drag.current = { id: e.pointerId, x: e.clientX, y: e.clientY, ...open('drag'), moved: false }
  }

  function slide(e: PointerEvent<HTMLButtonElement>) {
    const d = drag.current
    if (!d || e.pointerId !== d.id || disabled) return
    if (e.clientY < d.top - 48 || e.clientY > d.bottom + 48) return cancel()
    const dx = (e.clientX - d.x) * (leftward ? -1 : 1)
    const dy = Math.abs(e.clientY - d.y)
    if (Math.max(Math.abs(dx), dy) > 4) d.moved = true
    if (e.type === 'pointermove') {
      setDistance(Math.max(0, Math.min(d.travel, dx)))
      return
    }
    drag.current = null
    if (dy > Math.abs(dx) && d.moved) return cancel()
    if (dx > 4 && dx >= d.travel * 0.8) {
      suppressReleaseClick()
      setTrack(null)
      onConfirm()
    } else if (!d.moved) {
      setDistance(0)
      setTrack(prev => prev && { ...prev, mode: 'hint' })
    } else cancel()
  }

  const { mode, ...style } = track ?? {}
  const travel = track ? Math.max(1, track.width - track.height) : 1
  return <>
    <button {...attrs} type="button" className={className} ref={button} disabled={disabled}
      aria-label={label} title={label}
      onPointerDown={start} onPointerMove={slide} onPointerUp={slide}
      onPointerCancel={cancel} onLostPointerCapture={() => { if (drag.current) cancel() }}
      onContextMenu={e => e.preventDefault()}
      onClick={e => {
        if (disabled) return
        if (desktop) {
          suppressClicksBriefly()
          onConfirm()
        } else if (e.detail === 0) open('keyboard')
      }}>
      <span className="slide-icon" aria-hidden="true">{!desktop && leftward && '«'}{icon}{!desktop && !leftward && '»'}</span>
      {!bar && <span className={meeting ? 'mtg-ctrl-label' : 'slide-label'}>{label}</span>}
    </button>
    {track && !disabled && <div className="slide-track" data-mode={mode} data-leftward={leftward} style={style} onPointerDown={mode === 'hint' ? start : undefined}>
      {mode === 'keyboard' ? (
        <button type="button" className="slide-confirm" autoFocus
          onBlur={() => setTrack(null)} onClick={() => { setTrack(null); onConfirm() }}>{confirm}</button>
      ) : <>
        <span className="slide-instruction" style={{ opacity: Math.max(0, 1 - distance / (travel * 0.4)) }}>{hint}</span>
        <span className="slide-knob" style={{ transform: `translateX(${leftward ? travel - distance : distance}px)` }} aria-hidden="true">{icon}</span>
      </>}
    </div>}
  </>
}
