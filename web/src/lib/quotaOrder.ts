import { useSyncExternalStore } from 'react'

export const QUOTA_ORDER_KEY = 'am.quotaEntryOrder'

function load(): string[] {
  try {
    const raw = localStorage.getItem(QUOTA_ORDER_KEY)
    if (!raw) return []
    const parsed: unknown = JSON.parse(raw)
    return Array.isArray(parsed) ? parsed.filter((x): x is string => typeof x === 'string') : []
  } catch {
    return []
  }
}

let order: string[] = load()
const listeners = new Set<() => void>()

function onStorage(e: StorageEvent) {
  if (e.key !== null && e.key !== QUOTA_ORDER_KEY) return
  const disk = load()
  if (disk.join('\n') !== order.join('\n')) {
    order = disk
    for (const fn of listeners) fn()
  }
}

let storageWindow: Window | null = null
function listenStorage() {
  if (typeof window === 'undefined') return
  if (storageWindow !== window) {
    storageWindow?.removeEventListener('storage', onStorage)
    storageWindow = window
  }
  window.addEventListener('storage', onStorage)
}
listenStorage()

function subscribe(fn: () => void) {
  listenStorage()
  listeners.add(fn)
  return () => listeners.delete(fn)
}

function snapshot(): readonly string[] {
  return order
}

export function useQuotaOrder(): readonly string[] {
  return useSyncExternalStore(subscribe, snapshot, snapshot)
}

export function setQuotaOrder(keys: readonly string[]): void {
  order = [...keys]
  try {
    localStorage.setItem(QUOTA_ORDER_KEY, JSON.stringify(order))
  } catch {
  }
  for (const fn of listeners) fn()
}

export function applyQuotaOrder<T>(entries: readonly T[], keys: readonly string[], keyOf: (e: T) => string): T[] {
  if (keys.length === 0) return [...entries]
  const rank = new Map(keys.map((k, i) => [k, i]))
  return entries
    .map((e, i) => ({ e, i, r: rank.get(keyOf(e)) ?? Number.POSITIVE_INFINITY }))
    .sort((a, b) => (a.r === b.r ? a.i - b.i : a.r - b.r))
    .map((x) => x.e)
}

export function movedQuotaOrder<T>(entries: readonly T[], keys: readonly string[], keyOf: (e: T) => string, fromKey: string, dir: 1 | -1): string[] {
  const ordered = applyQuotaOrder(entries, keys, keyOf)
  const out = ordered.map(keyOf)
  const i = out.indexOf(fromKey)
  const j = i + dir
  if (i < 0 || j < 0 || j >= out.length) return out
  ;[out[i], out[j]] = [out[j], out[i]]
  return out
}
