import { useLayoutEffect, useRef, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { create } from 'zustand'
import { isVoiceCallLive, useVoiceCallStore } from '../store/voiceCall'

const RANK = { page: 0, composer: 1, drawer: 2, dialog: 3 } as const

type Slot = { el: HTMLElement; rank: number }

const useSlots = create<{ slots: Slot[] }>(() => ({ slots: [] }))

export function useVoiceCallBarSlot(): HTMLElement | null {
  return useSlots((s) => s.slots.reduce<Slot | null>((best, slot) => (best && best.rank >= slot.rank ? best : slot), null)?.el ?? null)
}

export function inVoiceCallBarSlot(slot: HTMLElement | null, bar: ReactNode): ReactNode {
  return slot ? createPortal(bar, slot) : bar
}

export function VoiceCallBarSlot({ place }: { place: keyof typeof RANK }) {
  const live = useVoiceCallStore((s) => isVoiceCallLive(s.phase))
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const el = ref.current
    if (!live || !el) return
    useSlots.setState((s) => ({ slots: [...s.slots, { el, rank: RANK[place] }] }))
    return () => useSlots.setState((s) => ({ slots: s.slots.filter((slot) => slot.el !== el) }))
  }, [live, place])
  return live ? <div ref={ref} className={`vc-slot vc-slot-${place}`} /> : null
}
