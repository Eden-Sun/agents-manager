import { msUntil } from './quotaReset'

export const HOUR_MS = 60 * 60_000
export const FIVE_HOUR_MS = 5 * 3_600_000
export const DAY_MS = 86_400_000
export const THREE_DAYS_MS = 3 * DAY_MS
export const WEEK_MS = 7 * DAY_MS

export type QuotaScaleUnit = '3d' | '1d'

export interface WindowScale {
  unit: QuotaScaleUnit | null
  factor: number
  mark: number | null
}

export function windowScale(windowName: string, resetsAt: string | null | undefined, now: number, rescale = true): WindowScale {
  const left = msUntil(resetsAt, now)
  if (left === null || left <= 0) return { unit: null, factor: 1, mark: null }
  if (windowName === '5h') return { unit: null, factor: 1, mark: Math.min(100, (left / FIVE_HOUR_MS) * 100) }
  if (rescale && left < DAY_MS) {
    return {
      unit: '1d',
      factor: 7,
      mark: Math.min(100, (left / DAY_MS) * 100),
    }
  }
  if (rescale && left < THREE_DAYS_MS) {
    return {
      unit: '3d',
      factor: 7 / 3,
      mark: Math.min(100, (left / THREE_DAYS_MS) * 100),
    }
  }
  return {
    unit: null,
    factor: 1,
    mark: Math.min(100, (left / WEEK_MS) * 100),
  }
}

export function scaledFillPct(pct: number, factor: number): number {
  return Math.min(100, Math.max(0, pct * factor))
}

export function scaledWindowName(name: string, unit: QuotaScaleUnit | null): string {
  return (name === '7d' || name === '週') && unit ? unit : name
}

export function fiveHourSoonMinutes(windowName: string, resetsAt: string | null | undefined, now: number): number | null {
  if (windowName !== '5h') return null
  const left = msUntil(resetsAt, now)
  if (left === null || left <= 0 || left >= HOUR_MS) return null
  return Math.min(59, Math.max(1, Math.ceil(left / 60_000)))
}
