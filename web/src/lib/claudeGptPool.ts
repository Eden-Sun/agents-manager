import type { QuotaWindow } from '../api/types'
import { leftPct } from './quotaLeft'

export type PoolTag = '5h' | '7d'
export type PoolOverlay = { pct: number; low: boolean; critical: boolean }
export type ClaudeGptPool = {
  notStarted: boolean
  pct: number
  tag: PoolTag | null
  window: QuotaWindow | null
  overlay: PoolOverlay | null
}

export function claudeGptPool(five: QuotaWindow | null | undefined, week: QuotaWindow | null | undefined): ClaudeGptPool | null {
  const present = [
    { tag: '5h' as const, w: five ?? null },
    { tag: '7d' as const, w: week ?? null },
  ].flatMap(({ tag, w }) => (w ? [{ tag, w, pct: leftPct(w.used_pct) }] : []))
  if (present.length === 0) return null
  if (present.every(({ w, pct }) => !w.resets_at && pct === 100)) {
    return { notStarted: true, pct: 100, tag: null, window: null, overlay: null }
  }
  const bottleneck = present.reduce((best, cur) => {
    if (cur.pct !== best.pct) return cur.pct < best.pct ? cur : best
    if (Boolean(cur.w.resets_at) !== Boolean(best.w.resets_at)) return cur.w.resets_at ? cur : best
    return best
  })
  const other = present.find((p) => p !== bottleneck)
  const overlay = other && other.pct > bottleneck.pct ? { pct: other.pct, low: other.w.low, critical: other.w.critical } : null
  return { notStarted: false, pct: bottleneck.pct, tag: bottleneck.tag, window: bottleneck.w, overlay }
}
