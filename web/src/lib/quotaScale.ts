export const DAY_MS = 86_400_000
export const THREE_DAYS_MS = 3 * DAY_MS
export const WEEK_MS = 7 * DAY_MS

export type QuotaScaleUnit = '3d' | '1d'

export interface WindowScale {
  unit: QuotaScaleUnit | null
  factor: number
  mark: number | null
  rawMark: number | null
}

export function windowScale(spanMs: number, resetsAt: string | null | undefined, now: number): WindowScale {
  if (!resetsAt) return { unit: null, factor: 1, mark: null, rawMark: null }
  const t = new Date(resetsAt).getTime()
  if (Number.isNaN(t)) return { unit: null, factor: 1, mark: null, rawMark: null }
  const left = t - now
  const rawMark = left <= 0 ? 0 : Math.min(100, (left / spanMs) * 100)
  if (spanMs !== WEEK_MS) return { unit: null, factor: 1, mark: rawMark, rawMark }
  if (left < DAY_MS) {
    return {
      unit: '1d',
      factor: 7,
      mark: left <= 0 ? 0 : Math.min(100, (left / DAY_MS) * 100),
      rawMark,
    }
  }
  if (left < THREE_DAYS_MS) {
    return {
      unit: '3d',
      factor: 7 / 3,
      mark: Math.min(100, (left / THREE_DAYS_MS) * 100),
      rawMark,
    }
  }
  return { unit: null, factor: 1, mark: rawMark, rawMark }
}

export function scaledFillPct(pct: number, factor: number): number {
  return Math.min(100, Math.max(0, pct * factor))
}

export function scaledWindowName(name: string, unit: QuotaScaleUnit | null): string {
  return name === '7d' && unit ? unit : name
}

export function weekScaleLabel(resetsAt: string | null | undefined, now: number): string {
  return scaledWindowName('7d', windowScale(WEEK_MS, resetsAt, now).unit)
}
