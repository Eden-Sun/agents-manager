import { rawTransport } from './index'
import { isRec, num, optStr } from './normalize'

export interface GeminiApiBalanceAnchor {
  usd: number
  at: string
}

export interface GeminiApiBalance {
  enabled: boolean
  configured: boolean
  error?: string
  as_of: string
  anchor?: GeminiApiBalanceAnchor
  spent_usd?: number
  remaining_usd?: number
  uncertain_usd?: number
  remaining_floor_usd?: number
  uncertain_calls?: number
  credit_exhausted?: boolean
  credit_exhausted_since?: string | null
}

const usd = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? v : undefined)
const count = (v: unknown) => (typeof v === 'number' && Number.isFinite(v) ? Math.trunc(v) : undefined)

export function toGeminiApiBalance(raw: unknown): GeminiApiBalance {
  const r = isRec(raw) ? raw : {}
  const anchor = isRec(r.anchor) ? { usd: num(r.anchor.usd, 0), at: optStr(r.anchor.at) ?? '' } : undefined
  return {
    enabled: r.enabled === true,
    configured: r.configured === true,
    error: optStr(r.error) ?? undefined,
    as_of: optStr(r.as_of) ?? '',
    anchor,
    spent_usd: usd(r.spent_usd),
    remaining_usd: usd(r.remaining_usd),
    uncertain_usd: usd(r.uncertain_usd),
    remaining_floor_usd: usd(r.remaining_floor_usd),
    uncertain_calls: count(r.uncertain_calls),
    credit_exhausted: r.credit_exhausted === true,
    credit_exhausted_since: optStr(r.credit_exhausted_since),
  }
}

export async function fetchGeminiApiBalance(): Promise<GeminiApiBalance> {
  return toGeminiApiBalance(await rawTransport.request('GET', '/gemini-api/balance'))
}

export async function putGeminiApiBalanceAnchor(usd: number, at?: string): Promise<GeminiApiBalance> {
  const body = { usd, at }
  return toGeminiApiBalance(await rawTransport.request('PUT', '/gemini-api/balance-anchor', body))
}
