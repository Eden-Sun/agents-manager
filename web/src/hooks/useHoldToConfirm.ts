import { useCallback, useEffect, useRef, useState } from 'react'
import type { MouseEvent as ReactMouseEvent, PointerEvent as ReactPointerEvent } from 'react'

const HOLD_MS = 1000
const MOVE_CANCEL_PX = 24
const HINT_MS = 1500
const STRAY_CLICK_WINDOW_MS = 800
const SWALLOW_AFTER_LIFT_MS = 400

let swallowPointerId: number | null = null
let swallowUntil = 0
let swallowDoc: Document | null = null

function disarmPostHoldClickSwallow(): void {
  swallowPointerId = null
  swallowUntil = 0
  const doc = swallowDoc
  swallowDoc = null
  if (typeof window !== 'undefined') {
    window.removeEventListener('pointerdown', onSwallowDisarm, true)
    window.removeEventListener('pointerup', onSwallowLift, true)
    window.removeEventListener('pointercancel', onSwallowLift, true)
    window.removeEventListener('click', onSwallowClick, true)
  }
  doc?.removeEventListener('visibilitychange', onSwallowVis)
}

function onSwallowDisarm(): void {
  disarmPostHoldClickSwallow()
}

function onSwallowLift(e: PointerEvent): void {
  if (swallowPointerId === null || e.pointerId !== swallowPointerId) return
  swallowPointerId = null
  swallowUntil = Date.now() + SWALLOW_AFTER_LIFT_MS
}

function onSwallowVis(): void {
  if (document.hidden) disarmPostHoldClickSwallow()
}

function onSwallowClick(e: MouseEvent): void {
  if (swallowPointerId === null && Date.now() > swallowUntil) {
    disarmPostHoldClickSwallow()
    return
  }
  e.preventDefault()
  e.stopPropagation()
}

export function resetPostHoldClickSwallowForTest(): void {
  disarmPostHoldClickSwallow()
}

export function armPostHoldClickSwallow(pointerId: number): void {
  if (typeof window === 'undefined') return
  if (swallowDoc && swallowDoc !== document) disarmPostHoldClickSwallow()
  swallowPointerId = pointerId
  swallowUntil = 0
  swallowDoc = document
  window.addEventListener('pointerdown', onSwallowDisarm, true)
  window.addEventListener('pointerup', onSwallowLift, true)
  window.addEventListener('pointercancel', onSwallowLift, true)
  window.addEventListener('click', onSwallowClick, true)
  document.addEventListener('visibilitychange', onSwallowVis)
}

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
  showHint: boolean
  bind: HoldToConfirmBind
}

export function useHoldToConfirm(onConfirm: (pointerId: number | null) => void): HoldToConfirmState {
  const [holding, setHolding] = useState(false)
  const [showHint, setShowHint] = useState(false)
  const confirmRef = useRef(onConfirm)
  confirmRef.current = onConfirm
  const activeId = useRef<number | null>(null)
  const startX = useRef(0)
  const startY = useRef(0)
  const doneTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const hintTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const lastPointerDownAt = useRef(0)
  const pendingClick = useRef(false)

  const clearDoneTimer = useCallback(() => {
    if (doneTimer.current !== null) clearTimeout(doneTimer.current)
    doneTimer.current = null
  }, [])

  const cancelPress = useCallback(() => {
    activeId.current = null
    clearDoneTimer()
    setHolding(false)
  }, [clearDoneTimer])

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
      clearDoneTimer()
      if (hintTimer.current !== null) clearTimeout(hintTimer.current)
      hintTimer.current = null
    }
  }, [cancelPress, clearDoneTimer])

  const onPointerDown = useCallback(
    (e: ReactPointerEvent) => {
      if (activeId.current !== null) return
      if (e.button !== 0) return
      activeId.current = e.pointerId
      startX.current = e.clientX
      startY.current = e.clientY
      lastPointerDownAt.current = Date.now()
      pendingClick.current = true
      if (hintTimer.current !== null) clearTimeout(hintTimer.current)
      hintTimer.current = null
      setShowHint(false)
      setHolding(true)
      try {
        e.currentTarget.setPointerCapture(e.pointerId)
      } catch {
      }
      doneTimer.current = setTimeout(() => {
        if (activeId.current === null) return
        const pointerId = activeId.current
        activeId.current = null
        clearDoneTimer()
        setHolding(false)
        if (typeof navigator !== 'undefined' && typeof navigator.vibrate === 'function') navigator.vibrate(30)
        armPostHoldClickSwallow(pointerId)
        confirmRef.current(pointerId)
      }, HOLD_MS)
    },
    [clearDoneTimer],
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
    confirmRef.current(null)
  }, [])

  const onContextMenu = useCallback((e: ReactMouseEvent) => {
    e.preventDefault()
  }, [])

  return { holding, showHint, bind: { onPointerDown, onPointerMove, onPointerUp, onPointerCancel, onClick, onContextMenu } }
}
