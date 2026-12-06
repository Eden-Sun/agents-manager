import type { QuotaWindow } from '../api/types'
import { leftPct } from './quotaLeft'

export type PoolTag = '5h' | '7d'
export type PoolWindow = { pct: number; window: QuotaWindow; low: boolean; critical: boolean }
export type ClaudeGptPool = {
  notStarted: boolean
  pct: number
  tag: PoolTag | null
  window: QuotaWindow | null
  five: PoolWindow | null
  week: PoolWindow | null
}

function poolWindow(w: QuotaWindow | null | undefined): PoolWindow | null {
  if (!w) return null
  return { pct: leftPct(w.used_pct), window: w, low: w.low, critical: w.critical }
}

export function claudeGptPool(five: QuotaWindow | null | undefined, week: QuotaWindow | null | undefined): ClaudeGptPool | null {
  const f = poolWindow(five)
  const k = poolWindow(week)
  const present = [
    ...(f ? [{ tag: '5h' as const, p: f }] : []),
    ...(k ? [{ tag: '7d' as const, p: k }] : []),
  ]
  if (present.length === 0) return null
  if (present.every(({ p }) => !p.window.resets_at && p.pct === 100)) {
    return { notStarted: true, pct: 100, tag: null, window: null, five: f, week: k }
  }
  const bottleneck = present.reduce((best, cur) => {
    if (cur.p.pct !== best.p.pct) return cur.p.pct < best.p.pct ? cur : best
    if (Boolean(cur.p.window.resets_at) !== Boolean(best.p.window.resets_at)) return cur.p.window.resets_at ? cur : best
    return best
  })
  return { notStarted: false, pct: bottleneck.p.pct, tag: bottleneck.tag, window: bottleneck.p.window, five: f, week: k }
}
