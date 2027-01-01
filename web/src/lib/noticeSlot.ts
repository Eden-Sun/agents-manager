import { useSyncExternalStore } from 'react'

let slot: HTMLElement | null = null
const listeners = new Set<() => void>()

export function setNoticeSlot(el: HTMLElement | null) {
  if (el === slot) return
  slot = el
  for (const l of listeners) l()
}

const subscribe = (l: () => void) => {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}

export const useNoticeSlot = () => useSyncExternalStore(subscribe, () => slot)
