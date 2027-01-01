import { useSyncExternalStore } from 'react'

let slot: HTMLElement | null = null
let home: HTMLElement | null = null
let host: HTMLElement | null = null
const listeners = new Set<() => void>()

function place() {
  const to = slot ?? home
  if (!host || !to || host.parentNode === to) return
  const active = host.ownerDocument.activeElement
  const focused = active instanceof HTMLElement && host.contains(active) ? active : null
  if (host.isConnected && to.isConnected && typeof to.moveBefore === 'function') to.moveBefore(host, null)
  else to.appendChild(host)
  if (focused && host.ownerDocument.activeElement !== focused) focused.focus({ preventScroll: true })
}

export function createNoticeHost(): HTMLElement {
  const el = document.createElement('div')
  el.className = 'notices-host'
  return el
}

export function mountNoticeHost(el: HTMLElement, at: HTMLElement | null): () => void {
  host = el
  home = at
  place()
  return () => {
    el.remove()
    host = null
    home = null
  }
}

export function setNoticeSlot(el: HTMLElement | null) {
  if (el === slot) return
  slot = el
  place()
  for (const l of listeners) l()
}

const subscribe = (l: () => void) => {
  listeners.add(l)
  return () => {
    listeners.delete(l)
  }
}

export const useNoticeSlot = () => useSyncExternalStore(subscribe, () => slot)
