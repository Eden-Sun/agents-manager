import type { ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { create } from 'zustand'

const RANK = { page: 0, composer: 1, drawer: 2, dialog: 3 } as const

export type VoiceCallBarPlace = keyof typeof RANK

type Slot = { el: HTMLElement; rank: number }

const useSlots = create<{ slots: Slot[] }>(() => ({ slots: [] }))

export function registerVoiceCallBarSlot(el: HTMLElement, place: VoiceCallBarPlace): () => void {
  useSlots.setState((s) => ({ slots: [...s.slots, { el, rank: RANK[place] }] }))
  return () => useSlots.setState((s) => ({ slots: s.slots.filter((slot) => slot.el !== el) }))
}

export function useVoiceCallBarSlot(): HTMLElement | null {
  return useSlots((s) => s.slots.reduce<Slot | null>((best, slot) => (best && best.rank >= slot.rank ? best : slot), null)?.el ?? null)
}

export function inVoiceCallBarSlot(slot: HTMLElement | null, bar: ReactNode): ReactNode {
  return slot ? createPortal(bar, slot) : bar
}
