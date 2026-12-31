import { useCallback } from 'react'
import { create } from 'zustand'

const SHORT_LIST = 120

export const useMeetingFloatSlot = create<{ els: Record<string, HTMLElement | null> }>(() => ({ els: {} }))

export function MeetingFloatSlot({ botId }: { botId: string }) {
  const ref = useCallback((el: HTMLDivElement | null) => {
    useMeetingFloatSlot.setState(s => ({ els: { ...s.els, [botId]: el } }))
    const wrap = el?.parentElement
    if (!el || !wrap || typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(() => el.toggleAttribute('data-short', wrap.clientHeight < SHORT_LIST))
    observer.observe(wrap)
    return () => {
      observer.disconnect()
      useMeetingFloatSlot.setState(s => ({ els: { ...s.els, [botId]: null } }))
    }
  }, [botId])
  return <div className="meeting-float" ref={ref} />
}
