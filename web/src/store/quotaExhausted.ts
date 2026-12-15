import { useSyncExternalStore } from 'react'
import { LOCAL_HOST } from '../api/types'
import type { BotKind, KindQuota } from '../api/types'
import { leftPct } from '../lib/quotaLeft'

export const QUOTA_EXHAUSTED_KEY = 'am.exhaustedQuotaKeys'

export type ExhaustedMap = Readonly<Record<string, number | null>>

export function quotaEntryKey(host: string, kind: BotKind, identity: string | null): string {
  return `${host || LOCAL_HOST}|${kind}|${identity ?? ''}`
}

export function weeklyRemainingOf(q: KindQuota | null | undefined): number | null {
  const w = q?.seven_day ?? q?.claude_gpt_weekly ?? q?.argon_weekly
  return w ? leftPct(w.used_pct) : null
}

export function quotaPoolKey(baseKey: string, pool: string): string {
  return `${baseKey}:${pool}`
}

export function claudePoolWeeklyRemainingOf(q: KindQuota | null | undefined): number | null {
  const w = q?.claude_gpt_weekly
  return w ? leftPct(w.used_pct) : null
}

function load(): Record<string, number | null> {
  try {
    const raw = localStorage.getItem(QUOTA_EXHAUSTED_KEY)
    if (!raw) return {}
    const parsed: unknown = JSON.parse(raw)
    if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return {}
    const out: Record<string, number | null> = {}
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      if (v === null || typeof v === 'number') out[k] = v
    }
    return out
  } catch {
    return {}
  }
}

export function mergeExhausted(
  prev: Record<string, number | null>,
  next: Record<string, number | null>,
  disk: Record<string, number | null>,
): Record<string, number | null> {
  const out = { ...disk }
  for (const k of Object.keys(prev)) if (!(k in next)) delete out[k]
  for (const [k, v] of Object.entries(next)) if (!(k in prev) || prev[k] !== v) out[k] = v
  return out
}

function sameMap(a: Record<string, number | null>, b: Record<string, number | null>): boolean {
  const ak = Object.keys(a)
  return ak.length === Object.keys(b).length && ak.every((k) => k in b && a[k] === b[k])
}

let exhausted: Record<string, number | null> = load()
const listeners = new Set<() => void>()

function adopt(next: Record<string, number | null>) {
  exhausted = next
  for (const fn of listeners) fn()
}

function publish(next: Record<string, number | null>) {
  let merged = next
  try {
    merged = mergeExhausted(exhausted, next, load())
    localStorage.setItem(QUOTA_EXHAUSTED_KEY, JSON.stringify(merged))
  } catch {
  }
  adopt(merged)
}

function onStorage(e: StorageEvent) {
  if (e.key !== null && e.key !== QUOTA_EXHAUSTED_KEY) return
  const disk = load()
  if (!sameMap(disk, exhausted)) adopt(disk)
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

function snapshot(): ExhaustedMap {
  return exhausted
}

export function useExhaustedQuota(): ExhaustedMap {
  return useSyncExternalStore(subscribe, snapshot, snapshot)
}

export function setQuotaExhausted(key: string, on: boolean, weeklyRemaining: number | null): void {
  const next = { ...exhausted }
  if (on) next[key] = weeklyRemaining
  else delete next[key]
  publish(next)
}

export function isQuotaExhausted(map: ExhaustedMap, key: string): boolean {
  return key in map
}

export function weeklyIncreased(baseline: number | null, weekly: number | null): boolean {
  if (weekly === null || baseline === null) return false
  return weekly > baseline
}
