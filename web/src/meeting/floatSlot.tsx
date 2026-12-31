import { useCallback } from 'react'
import { create } from 'zustand'

export const useMeetingFloatSlot = create<{ els: Record<string, HTMLElement | null> }>(() => ({ els: {} }))

export function MeetingFloatSlot({ botId }: { botId: string }) {
  const ref = useCallback((el: HTMLDivElement | null) => {
    useMeetingFloatSlot.setState(s => ({ els: { ...s.els, [botId]: el } }))
  }, [botId])
  return <div className="meeting-float" ref={ref} />
}
