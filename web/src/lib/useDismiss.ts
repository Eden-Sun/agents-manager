import { useEffect, useRef, type RefObject } from 'react'

export function useDismiss<T extends Element = Element>(
  open: boolean,
  ref: RefObject<T | null>,
  close: (via: 'outside' | 'escape') => void,
  press: 'mousedown' | 'pointerdown' = 'mousedown',
): void {
  const closeRef = useRef(close)
  useEffect(() => {
    closeRef.current = close
  })

  useEffect(() => {
    if (!open) return
    const onDoc = (e: MouseEvent) => {
      const target = e.target as Element | null
      if (target?.closest?.('[data-screenshot-overlay]')) return
      if (ref.current && !ref.current.contains(e.target as Node)) closeRef.current('outside')
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') closeRef.current('escape')
    }
    document.addEventListener(press, onDoc)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener(press, onDoc)
      document.removeEventListener('keydown', onKey)
    }
  }, [open, ref, press])
}
