import { msUntil } from './quotaReset'

const FIVE_HOUR_MS = 5 * 3_600_000
const WEEK_MS = 7 * 86_400_000

export function timeMark(windowName: string, resetsAt: string | null | undefined, now: number): number | null {
  const left = msUntil(resetsAt, now)
  if (left === null || left <= 0) return null
  return Math.min(100, (left / (windowName === '5h' ? FIVE_HOUR_MS : WEEK_MS)) * 100)
}
