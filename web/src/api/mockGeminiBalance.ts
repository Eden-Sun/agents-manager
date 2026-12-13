const initialSearch = typeof location === 'undefined' ? '' : location.search

let anchorUsd = 20
let anchorAt = '2026-11-10T00:00:00.000Z'

export function mockGeminiBalance(search: string = initialSearch): unknown {
  const params = new URLSearchParams(search)
  const now = new Date().toISOString()
  const exhausted = params.get('mock_gemini_credit') === 'exhausted'
  if (params.get('mock_gemini_balance') === 'not_configured') {
    return { enabled: true, configured: false, as_of: now, credit_exhausted: exhausted, credit_exhausted_since: exhausted ? new Date(Date.now() - 3600_000).toISOString() : null }
  }
  const spent = 1.58
  return {
    enabled: true,
    configured: true,
    anchor: { usd: anchorUsd, at: anchorAt },
    spent_usd: spent,
    remaining_usd: anchorUsd - spent,
    uncertain_usd: 0,
    remaining_floor_usd: anchorUsd - spent,
    uncertain_calls: 0,
    as_of: now,
    credit_exhausted: exhausted,
    credit_exhausted_since: exhausted ? new Date(Date.now() - 3600_000).toISOString() : null,
  }
}

export function mockPutGeminiAnchor(body: unknown): unknown {
  const rec = (body ?? {}) as Record<string, unknown>
  if (typeof rec.usd === 'number' && Number.isFinite(rec.usd) && rec.usd >= 0) {
    anchorUsd = rec.usd
    anchorAt = typeof rec.at === 'string' ? rec.at : new Date().toISOString()
  }
  return mockGeminiBalance()
}
