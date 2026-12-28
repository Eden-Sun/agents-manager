import type { QuotaWindow } from '../api/types'
import { leftPct } from './quotaLeft'

export function fiveHourLeft(w: QuotaWindow | null | undefined, nowMs: number): number | null {
  if (!w) return null
  const reset = w.resets_at ? Date.parse(w.resets_at) : NaN
  return reset <= nowMs ? 100 : leftPct(w.used_pct)
}
