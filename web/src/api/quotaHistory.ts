import { useEffect, useState } from 'react'
import { rawTransport } from './index'
import type { BotKind } from './types'
import { HOUR_MS, WEEK_MS } from '../lib/quotaScale'
import type { QuotaHistorySample } from '../lib/quotaDailyMarks'

export interface QuotaDailyHistory {
  sevenDay: QuotaHistorySample[]
  fable: QuotaHistorySample[]
  claudeGptWeekly: QuotaHistorySample[]
}

export interface QuotaHistoryRow {
  key: string
  pool: string
  five_used: number
  week_used: number
  at: string
}

export interface QuotaHistoryResponse {
  samples?: QuotaHistoryRow[]
}

const EMPTY: QuotaDailyHistory = { sevenDay: [], fable: [], claudeGptWeekly: [] }
const CACHE_TTL_MS = 60_000
const cache = new Map<string, { at: number; data: QuotaDailyHistory }>()

function mockSamples(now: number, points: [number, number][]): QuotaHistorySample[] {
  return points.map(([hoursAgo, leftPct]) => ({ at: now - hoursAgo * HOUR_MS, leftPct }))
}

function mockHistoryFor(host: string, kind: BotKind, identity: string | null, now: number): QuotaDailyHistory {
  if (host === 'local' && kind === 'agy') {
    return {
      sevenDay: mockSamples(now, [
        [120, 97],
        [96, 88],
        [72, 75],
        [48, 60],
        [24, 41],
        [1, 19],
      ]),
      fable: [],
      claudeGptWeekly: mockSamples(now, [
        [144, 98],
        [120, 93],
        [96, 85],
        [72, 66],
        [48, 49],
        [24, 27],
        [1, 9],
      ]),
    }
  }
  if (host !== 'local' || kind !== 'claude') return EMPTY
  if (!identity || identity === 'cc0') {
    return {
      sevenDay: mockSamples(now, [
        [144, 96],
        [120, 84],
        [96, 68],
        [72, 49],
        [48, 30],
        [24, 12],
        [1, 3],
      ]),
      fable: mockSamples(now, [
        [120, 95],
        [96, 82],
        [72, 64],
        [48, 41],
        [24, 18],
        [1, 0],
      ]),
      claudeGptWeekly: [],
    }
  }
  if (identity === 'cc1') {
    return {
      sevenDay: mockSamples(now, [
        [48, 96],
        [24, 83],
        [1, 70],
      ]),
      fable: [],
      claudeGptWeekly: [],
    }
  }
  if (identity === 'cc2') {
    return {
      sevenDay: mockSamples(now, [
        [72, 92],
        [48, 78],
        [24, 63],
        [1, 49],
      ]),
      fable: [],
      claudeGptWeekly: [],
    }
  }
  return EMPTY
}

export function parseQuotaHistoryResponse(res: QuotaHistoryResponse | null | undefined, fullKey: string): QuotaDailyHistory {
  const rows = Array.isArray(res?.samples) ? res.samples : []
  const sevenDay: QuotaHistorySample[] = []
  const fable: QuotaHistorySample[] = []
  const claudeGptWeekly: QuotaHistorySample[] = []
  for (const row of rows) {
    if (row.key !== fullKey) continue
    const at = Date.parse(row.at)
    if (!Number.isFinite(at)) continue
    if (row.pool === 'main' || row.pool === 'seven_day') {
      if (Number.isFinite(row.week_used)) sevenDay.push({ at, leftPct: Math.min(100, Math.max(0, 100 - row.week_used)) })
    } else if (row.pool === 'claude_gpt' || row.pool === 'claude_gpt_seven_day') {
      if (Number.isFinite(row.week_used)) claudeGptWeekly.push({ at, leftPct: Math.min(100, Math.max(0, 100 - row.week_used)) })
    } else if (row.pool === 'fable') {
      if (Number.isFinite(row.five_used)) fable.push({ at, leftPct: Math.min(100, Math.max(0, 100 - row.five_used)) })
    }
  }
  return { sevenDay, fable, claudeGptWeekly }
}

export function resetQuotaHistoryCache(): void {
  cache.clear()
}

export async function fetchQuotaDailyHistory(
  host: string,
  kind: BotKind,
  identity: string | null,
  fullKey: string,
  now = Date.now(),
): Promise<QuotaDailyHistory> {
  if (rawTransport.mock) return mockHistoryFor(host, kind, identity, now)
  const hit = cache.get(fullKey)
  if (hit && now - hit.at < CACHE_TTL_MS) return hit.data
  const since = new Date(now - WEEK_MS - HOUR_MS).toISOString()
  const until = new Date(now + 60_000).toISOString()
  const params = new URLSearchParams({ identity: fullKey, since, until })
  try {
    const res = (await rawTransport.request('GET', `/quota/history?${params.toString()}`)) as QuotaHistoryResponse | null | undefined
    const data = parseQuotaHistoryResponse(res, fullKey)
    cache.set(fullKey, { at: now, data })
    return data
  } catch {
    return EMPTY
  }
}

export function useQuotaDailyHistory(
  host: string,
  kind: BotKind,
  identity: string | null,
  fullKey: string,
  enabled: boolean,
): QuotaDailyHistory {
  const [data, setData] = useState<QuotaDailyHistory>(EMPTY)
  useEffect(() => {
    if (!enabled) return
    let alive = true
    void fetchQuotaDailyHistory(host, kind, identity, fullKey).then((res) => {
      if (alive) setData(res)
    })
    return () => {
      alive = false
    }
  }, [host, kind, identity, fullKey, enabled])
  return enabled ? data : EMPTY
}
