import { useEffect, useState } from 'react'
import { rawTransport } from './index'
import type { BotKind } from './types'
import { HOUR_MS } from '../lib/quotaScale'
import type { QuotaHistorySample } from '../lib/quotaDailyMarks'

export interface QuotaDailyHistory {
  sevenDay: QuotaHistorySample[]
  fable: QuotaHistorySample[]
}

const EMPTY: QuotaDailyHistory = { sevenDay: [], fable: [] }
const CACHE_TTL_MS = 60_000
const cache = new Map<string, { at: number; data: QuotaDailyHistory }>()

function mockSamples(now: number, points: [number, number][]): QuotaHistorySample[] {
  return points.map(([hoursAgo, leftPct]) => ({ at: now - hoursAgo * HOUR_MS, leftPct }))
}

function mockHistoryFor(host: string, kind: BotKind, identity: string | null, now: number): QuotaDailyHistory {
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
    }
  }
  return EMPTY
}

export function resetQuotaHistoryCache(): void {
  cache.clear()
}

export async function fetchQuotaDailyHistory(
  host: string,
  kind: BotKind,
  identity: string | null,
  now = Date.now(),
): Promise<QuotaDailyHistory> {
  if (rawTransport.mock) return mockHistoryFor(host, kind, identity, now)
  const key = `${host}|${kind}|${identity ?? ''}`
  const hit = cache.get(key)
  if (hit && now - hit.at < CACHE_TTL_MS) return hit.data
  return EMPTY
}

export function useQuotaDailyHistory(
  host: string,
  kind: BotKind,
  identity: string | null,
  enabled: boolean,
): QuotaDailyHistory {
  const [data, setData] = useState<QuotaDailyHistory>(EMPTY)
  useEffect(() => {
    if (!enabled) return
    let alive = true
    void fetchQuotaDailyHistory(host, kind, identity).then((res) => {
      if (alive) setData(res)
    })
    return () => {
      alive = false
    }
  }, [host, kind, identity, enabled])
  return enabled ? data : EMPTY
}
