import type { BotKind, QuotaWindow } from '../api/types'

export function carriedOverAt(w: Pick<QuotaWindow, 'observed_at'> | null | undefined, updatedAt: string | null | undefined): string | null {
  const observed = w?.observed_at
  if (!observed) return null
  const at = Date.parse(observed)
  const rec = Date.parse(updatedAt ?? '')
  if (Number.isNaN(at) || Number.isNaN(rec)) return null
  return at < rec ? observed : null
}

export function windowUpdatedAt(w: Pick<QuotaWindow, 'observed_at'> | null | undefined, updatedAt: string | null | undefined): string | null {
  const observed = w?.observed_at
  if (observed && !Number.isNaN(Date.parse(observed))) return observed
  if (updatedAt && !Number.isNaN(Date.parse(updatedAt))) return updatedAt
  return null
}

const NORMAL_PERIOD_MS: Partial<Record<BotKind, number>> = {
  claude: 10 * 60_000,
  codex: 5 * 60_000,
  agy: 5 * 60_000,
  muse: 5 * 60_000,
  grok: 5 * 60_000,
}

const MISSED_POLLS_FOR_STALE = 2

export function readingOverPeriod(kind: BotKind, updatedAt: string | null | undefined, now: number): boolean {
  if (!updatedAt) return false
  const at = Date.parse(updatedAt)
  if (Number.isNaN(at)) return false
  return now - at > (NORMAL_PERIOD_MS[kind] ?? 5 * 60_000) * MISSED_POLLS_FOR_STALE
}
