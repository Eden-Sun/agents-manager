import { useEffect } from 'react'
import { useStore } from '../store/store'
import { loadTurboMode } from '../store/turboMode'
import { turboSyncKey } from '../lib/turboMarks'

const SETTLE_MS = 400

export function useTurboModeSync(): void {
  const ready = useStore((s) => s.ready)
  const key = useStore((s) => turboSyncKey(s.bots, (id) => s.runs[id]?.state === 'running'))
  useEffect(() => {
    if (!ready) return
    const timer = window.setTimeout(() => {
      loadTurboMode().catch(() => {})
    }, SETTLE_MS)
    return () => window.clearTimeout(timer)
  }, [ready, key])
}
