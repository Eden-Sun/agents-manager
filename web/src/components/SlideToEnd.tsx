import { useEffect, useRef, useState, type PointerEvent, type ReactNode } from 'react'
import { useT } from '../lib/i18n'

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

export function SlideToEnd({ className, icon, meeting, bar, disabled, onConfirm, ...attrs }: Props) {
  const t = useT()
  const label = meeting ? t('滑動離開') : t('滑動掛斷')
  const hint = meeting ? t('滑到底離開') : t('滑到底掛斷')
  const confirm = meeting ? t('確定離開') : t('確定掛斷')
  const button = useRef<HTMLButtonElement>(null)
  const drag = useRef<{ id: number; x: number; travel: number; moved: boolean } | null>(null)
  const [track, setTrack] = useState<Track | null>(null)
  const [distance, setDistance] = useState(0)

  function open(mode: Track['mode']) {
    const el = button.current!
    const rect = el.getBoundingClientRect()
    const row = el.parentElement!.getBoundingClientRect()
    const width = bar ? Math.min(160, window.innerWidth - rect.left - 4) : row.right - rect.left
    setTrack({ mode, left: rect.left - row.left, top: rect.top - row.top - el.parentElement!.clientTop, width, height: rect.height })
    setDistance(0)
    return Math.max(1, width - rect.height)
  }

  function cancel() {
    drag.current = null
    setDistance(0)
    setTrack(prev => prev?.mode === 'drag' ? { ...prev, mode: 'return' } : null)
  }

  if (disabled && track) setTrack(null)

  useEffect(() => {
    if (!track) {
      drag.current = null
      return
    }
    const other = (e: globalThis.PointerEvent) => {
      if (drag.current && e.pointerId !== drag.current.id) {
        e.preventDefault()
        e.stopPropagation()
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
    if (disabled || e.button !== 0 || (!e.isPrimary && e.pointerType === 'touch')) return
    if (track?.mode === 'hint' && e.clientX > button.current!.getBoundingClientRect().right) return
    e.preventDefault()
    button.current!.setPointerCapture?.(e.pointerId)
    drag.current = { id: e.pointerId, x: e.clientX, travel: open('drag'), moved: false }
  }

  function move(e: PointerEvent<HTMLButtonElement>) {
    const d = drag.current
    if (!d || e.pointerId !== d.id) return
    const dx = e.clientX - d.x
    if (Math.abs(dx) > 4) d.moved = true
    setDistance(Math.max(0, Math.min(d.travel, dx)))
  }

  function release(e: PointerEvent<HTMLButtonElement>) {
    const d = drag.current
    if (!d || e.pointerId !== d.id || disabled) return
    drag.current = null
    const dx = e.clientX - d.x
    if (dx > 4 && dx >= d.travel * 0.8) {
      setTrack(null)
      onConfirm()
    } else if (!d.moved && Math.abs(dx) <= 4) {
      setDistance(0)
      setTrack(prev => prev && { ...prev, mode: 'hint' })
    } else cancel()
  }

  const { mode, ...style } = track ?? {}
  return <>
    <button {...attrs} type="button" className={className} ref={button} disabled={disabled}
      aria-label={label} title={label}
      onPointerDown={start} onPointerMove={move} onPointerUp={release}
      onPointerCancel={cancel} onLostPointerCapture={() => { if (drag.current) cancel() }}
      onContextMenu={e => e.preventDefault()}
      onClick={e => { if (e.detail === 0 && !disabled) open('keyboard') }}>
      <span className="slide-icon" aria-hidden="true">{icon}»</span>
      {!bar && <span className={meeting ? 'mtg-ctrl-label' : 'slide-label'}>{label}</span>}
    </button>
    {track && !disabled && <div className="slide-track" data-mode={mode} style={style} onPointerDown={mode === 'hint' ? start : undefined}>
      {mode === 'keyboard' ? (
        <button type="button" className="slide-confirm" autoFocus
          onBlur={() => setTrack(null)} onClick={() => { setTrack(null); onConfirm() }}>{confirm}</button>
      ) : <>
        <span className={track.width < 160 ? 'slide-tip' : 'slide-instruction'}>{hint}</span>
        <span className="slide-knob" style={{ transform: `translateX(${distance}px)` }} aria-hidden="true">{icon}</span>
      </>}
    </div>}
  </>
}
