import { useEffect, useLayoutEffect, useRef } from 'react'

export interface PollWhileVisibleOptions {
  onlineOnly?: boolean
  inFlightGuard?: boolean
}

export function pollGateOpen(onlineOnly: boolean): boolean {
  if (typeof document === 'undefined' || document.visibilityState !== 'visible') return false
  if (onlineOnly && typeof navigator !== 'undefined' && navigator.onLine === false) return false
  return true
}

export function usePollWhileVisible(
  tick: () => void | Promise<unknown>,
  ms: number | null,
  opts?: PollWhileVisibleOptions,
): void {
  const latest = useRef(tick)
  useLayoutEffect(() => {
    latest.current = tick
  })
  const pending = useRef(false)
  const queued = useRef(false)
  const onlineOnly = opts?.onlineOnly ?? false
  const inFlightGuard = opts?.inFlightGuard ?? false
  useEffect(() => {
    if (ms === null) return
    const start = () => {
      const r = latest.current()
      if (r !== undefined && r !== null && typeof (r as Promise<unknown>).then === 'function') {
        pending.current = true
        const settle = () => {
          pending.current = false
          if (queued.current) {
            queued.current = false
            if (pollGateOpen(onlineOnly)) start()
          }
        }
        void (r as Promise<unknown>).then(settle, settle)
      }
    }
    const run = (wake: boolean) => {
      if (!pollGateOpen(onlineOnly)) return
      if (!inFlightGuard) {
        void latest.current()
        return
      }
      if (pending.current) {
        if (wake) queued.current = true
        return
      }
      start()
    }
    const onVisible = () => run(true)
    const id = setInterval(() => run(false), ms)
    document.addEventListener('visibilitychange', onVisible)
    if (onlineOnly) window.addEventListener('online', onVisible)
    return () => {
      clearInterval(id)
      queued.current = false
      document.removeEventListener('visibilitychange', onVisible)
      if (onlineOnly) window.removeEventListener('online', onVisible)
    }
  }, [ms, onlineOnly, inFlightGuard])
}
