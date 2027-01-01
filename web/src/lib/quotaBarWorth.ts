import type { BotKind } from '../api/types'

export type QuotaWorthPool = 'five_hour' | 'seven_day' | 'fable'

export type QuotaBarWorth = {
  kind: BotKind
  plan: string
  identity?: string
  pool: QuotaWorthPool
  usdPerFull: number
  monthlyFeeUsd: number | null
  measuredOn: string
  nextChange: string | null
  derived?: true
  bothHosts?: true
}

export const CLAUDE_ULTRA_MONTHLY_FEE_USD = 200
export const CODEX_PLUS_MONTHLY_FEE_USD = 20
export const CLAUDE_CC1_MONTHLY_FEE_USD = 20

const ULTRA_WEEK: QuotaBarWorth = { kind: 'claude', plan: 'Ultra', pool: 'seven_day', usdPerFull: 4500, monthlyFeeUsd: CLAUDE_ULTRA_MONTHLY_FEE_USD, measuredOn: '2027-01-01', nextChange: '2027-01-04' }

export function cc1WeekFromUltra(monthlyFeeUsd: number | null): QuotaBarWorth[] {
  if (!monthlyFeeUsd) return []
  const usdPerFull = (ULTRA_WEEK.usdPerFull * monthlyFeeUsd) / CLAUDE_ULTRA_MONTHLY_FEE_USD
  return [{ ...ULTRA_WEEK, plan: 'Team', identity: 'cc1', usdPerFull, monthlyFeeUsd, derived: true }]
}

export const QUOTA_BAR_WORTH: readonly QuotaBarWorth[] = [
  ULTRA_WEEK,
  { kind: 'claude', plan: 'Ultra', pool: 'fable', usdPerFull: 2040, monthlyFeeUsd: CLAUDE_ULTRA_MONTHLY_FEE_USD, measuredOn: '2027-01-01', nextChange: '2027-01-04' },
  { kind: 'codex', plan: 'plus', pool: 'five_hour', usdPerFull: 17.5, monthlyFeeUsd: CODEX_PLUS_MONTHLY_FEE_USD, measuredOn: '2027-01-01', nextChange: null, bothHosts: true },
  { kind: 'codex', plan: 'plus', pool: 'seven_day', usdPerFull: 110, monthlyFeeUsd: CODEX_PLUS_MONTHLY_FEE_USD, measuredOn: '2027-01-01', nextChange: null, bothHosts: true },
  ...cc1WeekFromUltra(CLAUDE_CC1_MONTHLY_FEE_USD),
]

export function quotaBarWorth(
  kind: BotKind,
  plan: string | null | undefined,
  pool: QuotaWorthPool,
  identity: string | null = null,
): QuotaBarWorth | null {
  return QUOTA_BAR_WORTH.find((e) => e.kind === kind && e.plan === plan && e.pool === pool && (e.identity === undefined || e.identity === identity)) ?? null
}

export function fmtWorthUsd(usd: number): string {
  return usd.toLocaleString('en-US', { maximumFractionDigits: usd < 1000 ? 1 : 0 })
}

export function worthTimes(worth: QuotaBarWorth): string | null {
  if (worth.pool === 'five_hour' || !worth.monthlyFeeUsd) return null
  return (worth.usdPerFull / ((worth.monthlyFeeUsd * 7) / 30)).toFixed(1)
}
