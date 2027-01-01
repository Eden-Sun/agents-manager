import type { BotKind } from '../api/types'

export type QuotaWorthPool = 'five_hour' | 'seven_day' | 'fable'

export type QuotaBarWorth = {
  kind: BotKind
  plan: string
  pool: QuotaWorthPool
  usdPerFull: number
  monthlyFeeUsd: number | null
  measuredOn: string
  nextChange: string | null
}

export const CLAUDE_ULTRA_MONTHLY_FEE_USD_PENDING: number | null = null
export const CODEX_PLUS_MONTHLY_FEE_USD_PENDING: number | null = null

export const QUOTA_BAR_WORTH: readonly QuotaBarWorth[] = [
  { kind: 'claude', plan: 'Ultra', pool: 'seven_day', usdPerFull: 4500, monthlyFeeUsd: CLAUDE_ULTRA_MONTHLY_FEE_USD_PENDING, measuredOn: '2027-01-01', nextChange: '2027-01-04' },
  { kind: 'claude', plan: 'Ultra', pool: 'fable', usdPerFull: 2040, monthlyFeeUsd: CLAUDE_ULTRA_MONTHLY_FEE_USD_PENDING, measuredOn: '2027-01-01', nextChange: '2027-01-04' },
  { kind: 'codex', plan: 'plus', pool: 'five_hour', usdPerFull: 16.5, monthlyFeeUsd: CODEX_PLUS_MONTHLY_FEE_USD_PENDING, measuredOn: '2027-01-01', nextChange: null },
  { kind: 'codex', plan: 'plus', pool: 'seven_day', usdPerFull: 103, monthlyFeeUsd: CODEX_PLUS_MONTHLY_FEE_USD_PENDING, measuredOn: '2027-01-01', nextChange: null },
]

export function quotaBarWorth(kind: BotKind, plan: string | null | undefined, pool: QuotaWorthPool): QuotaBarWorth | null {
  return QUOTA_BAR_WORTH.find((e) => e.kind === kind && e.plan === plan && e.pool === pool) ?? null
}

export function fmtWorthUsd(usd: number): string {
  return usd.toLocaleString('en-US', { maximumFractionDigits: usd < 1000 ? 1 : 0 })
}

export function worthTimes(worth: QuotaBarWorth): string | null {
  if (worth.pool !== 'seven_day' || !worth.monthlyFeeUsd) return null
  return (worth.usdPerFull / ((worth.monthlyFeeUsd * 7) / 30)).toFixed(1)
}
