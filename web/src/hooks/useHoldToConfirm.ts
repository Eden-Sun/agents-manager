import { useCallback, useEffect, useRef, useState } from 'react'
import type { MouseEvent as ReactMouseEvent, PointerEvent as ReactPointerEvent } from 'react'

const HOLD_MS = 1000
const TICK_MS = 16
const MOVE_CANCEL_PX = 12
const HINT_MS = 1500
const STRAY_CLICK_WINDOW_MS = 800

export interface HoldToConfirmBind {
  onPointerDown: (e: ReactPointerEvent) => void
  onPointerMove: (e: ReactPointerEvent) => void
  onPointerUp: (e: ReactPointerEvent) => void
  onPointerCancel: (e: ReactPointerEvent) => void
  onClick: (e: ReactMouseEvent) => void
  onContextMenu: (e: ReactMouseEvent) => void
}

export interface HoldToConfirmState {
  holding: boolean
  progress: number
  showHint: boolean
  bind: HoldToConfirmBind
}

export function useHoldToConfirm(onConfirm: () => void): HoldToConfirmState {
  const [holding, setHolding] = useState(false)
  const [progress, setProgress] = useState(0)
  const [showHint, setShowHint] = useState(false)
  const confirmRef = useRef(onConfirm)
  confirmRef.current = onConfirm
  const activeId = useRef<number | null>(null)
  const startX = useRef(0)
  const startY = useRef(0)
  const ticks = useRef(0)
  const doneTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const tickTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const hintTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const lastPointerDownAt = useRef(0)
  const pendingClick = useRef(false)

  const clearPressTimers = useCallback(() => {
    if (doneTimer.current !== null) clearTimeout(doneTimer.current)
    if (tickTimer.current !== null) clearTimeout(tickTimer.current)
    doneTimer.current = null
    tickTimer.current = null
  }, [])

  const cancelPress = useCallback(() => {
    activeId.current = null
    clearPressTimers()
    ticks.current = 0
    setHolding(false)
    setProgress(0)
  }, [clearPressTimers])

  const showHintBriefly = useCallback(() => {
    setShowHint(true)
    if (hintTimer.current !== null) clearTimeout(hintTimer.current)
    hintTimer.current = setTimeout(() => {
      hintTimer.current = null
      setShowHint(false)
    }, HINT_MS)
  }, [])

  useEffect(() => {
    const onVis = () => {
      if (document.hidden) cancelPress()
    }
    document.addEventListener('visibilitychange', onVis)
    return () => {
      document.removeEventListener('visibilitychange', onVis)
      activeId.current = null
      clearPressTimers()
      if (hintTimer.current !== null) clearTimeout(hintTimer.current)
      hintTimer.current = null
    }
  }, [cancelPress, clearPressTimers])

  const onPointerDown = useCallback(
    (e: ReactPointerEvent) => {
      if (activeId.current !== null) return
      if (e.button !== 0) return
      activeId.current = e.pointerId
      startX.current = e.clientX
      startY.current = e.clientY
      ticks.current = 0
      lastPointerDownAt.current = Date.now()
      pendingClick.current = true
      if (hintTimer.current !== null) clearTimeout(hintTimer.current)
      hintTimer.current = null
      setShowHint(false)
      setHolding(true)
      setProgress(0)
      try {
        e.currentTarget.setPointerCapture(e.pointerId)
      } catch {
      }
      const reduced = typeof window.matchMedia === 'function' && window.matchMedia('(prefers-reduced-motion: reduce)').matches
      if (!reduced) {
        const step = () => {
          if (activeId.current === null) return
          ticks.current += 1
          setProgress(Math.min(1, (ticks.current * TICK_MS) / HOLD_MS))
          tickTimer.current = setTimeout(step, TICK_MS)
        }
        tickTimer.current = setTimeout(step, TICK_MS)
      }
      doneTimer.current = setTimeout(() => {
        if (activeId.current === null) return
        activeId.current = null
        clearPressTimers()
        ticks.current = 0
        setHolding(false)
        setProgress(0)
        if (typeof navigator !== 'undefined' && typeof navigator.vibrate === 'function') navigator.vibrate(30)
        confirmRef.current()
      }, HOLD_MS)
    },
    [clearPressTimers],
  )

  const onPointerMove = useCallback(
    (e: ReactPointerEvent) => {
      if (activeId.current === null || e.pointerId !== activeId.current) return
      const dx = e.clientX - startX.current
      const dy = e.clientY - startY.current
      if (Math.hypot(dx, dy) > MOVE_CANCEL_PX) cancelPress()
    },
    [cancelPress],
  )

  const onPointerUp = useCallback(
    (e: ReactPointerEvent) => {
      if (activeId.current === null || e.pointerId !== activeId.current) return
      cancelPress()
      showHintBriefly()
    },
    [cancelPress, showHintBriefly],
  )

  const onPointerCancel = useCallback(
    (e: ReactPointerEvent) => {
      if (activeId.current === null || e.pointerId !== activeId.current) return
      cancelPress()
    },
    [cancelPress],
  )

  const onClick = useCallback((e: ReactMouseEvent) => {
    if (pendingClick.current && Date.now() - lastPointerDownAt.current <= STRAY_CLICK_WINDOW_MS) {
      pendingClick.current = false
      return
    }
    pendingClick.current = false
    if (e.detail !== 0) return
    confirmRef.current()
  }, [])

  const onContextMenu = useCallback((e: ReactMouseEvent) => {
    e.preventDefault()
  }, [])

  return { holding, progress, showHint, bind: { onPointerDown, onPointerMove, onPointerUp, onPointerCancel, onClick, onContextMenu } }
}
