import { useEffect, useState } from 'react'
import type { BuildSlots } from '../api/buildSlots'
import { fetchBuildSlots } from '../api/buildSlots'
import { pollGateOpen } from '../hooks/usePollWhileVisible'

export const BUILD_SLOTS_POLL_MS = 10_000

let snap: BuildSlots | null = null
let lastPush = 0
let pushSeq = 0
let inflight: Promise<void> | null = null
let timer: ReturnType<typeof setInterval> | null = null
let tick: (() => void) | null = null
const listeners = new Set<() => void>()

function publish(next: BuildSlots | null) {
  snap = next
  for (const l of listeners) l()
}

function isSnapshot(v: unknown): v is BuildSlots {
  return typeof v === 'object' && v !== null && Array.isArray((v as BuildSlots).slots)
}

export function receiveBuildSlots(data: unknown) {
  if (!isSnapshot(data)) return
  lastPush = Date.now()
  pushSeq += 1
  publish(data)
}

export function reloadBuildSlots(): Promise<void> {
  if (inflight) return inflight
  const seqAtStart = pushSeq
  const run: Promise<void> = fetchBuildSlots()
    .then(
      (next: unknown) => {
        if (pushSeq === seqAtStart) publish(isSnapshot(next) ? next : null)
      },
      () => {
        if (snap === null && pushSeq === seqAtStart) publish(null)
      },
    )
    .finally(() => {
      if (inflight === run) inflight = null
    })
  inflight = run
  return run
}

export function useBuildSlots(): BuildSlots | null {
  const [s, setS] = useState(snap)
  useEffect(() => {
    const l = () => setS(snap)
    listeners.add(l)
    if (!snap && pollGateOpen(true)) void reloadBuildSlots()
    if (timer === null) {
      tick = () => {
        if (pollGateOpen(true) && Date.now() - lastPush >= BUILD_SLOTS_POLL_MS) void reloadBuildSlots()
      }
      timer = setInterval(tick, BUILD_SLOTS_POLL_MS)
      document.addEventListener('visibilitychange', tick)
      window.addEventListener('online', tick)
    }
    return () => {
      listeners.delete(l)
      if (listeners.size === 0 && timer) {
        clearInterval(timer)
        timer = null
        if (tick) {
          document.removeEventListener('visibilitychange', tick)
          window.removeEventListener('online', tick)
          tick = null
        }
      }
    }
  }, [])
  return s
}

export function resetBuildSlotsForTest() {
  snap = null
  lastPush = 0
  pushSeq = 0
  inflight = null
  listeners.clear()
  if (timer) clearInterval(timer)
  timer = null
  if (tick) {
    document.removeEventListener('visibilitychange', tick)
    window.removeEventListener('online', tick)
    tick = null
  }
}
