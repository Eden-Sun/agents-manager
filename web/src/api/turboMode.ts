import { rawTransport } from './index'

export interface TurboSettings {
  enabled: boolean
  skip_identities: string[]
  counts: { switched: number; waiting: number; excluded: number } | null
}

function toTurboSettings(v: unknown): TurboSettings {
  const raw = (v && typeof v === 'object' ? v : {}) as Record<string, unknown>
  const counts = raw.counts && typeof raw.counts === 'object' ? (raw.counts as Record<string, unknown>) : null
  const n = (x: unknown) => (typeof x === 'number' && Number.isFinite(x) && x > 0 ? Math.floor(x) : 0)
  return {
    enabled: raw.enabled === true,
    skip_identities: Array.isArray(raw.skip_identities) ? raw.skip_identities.filter((x): x is string => typeof x === 'string') : [],
    counts: counts ? { switched: n(counts.switched), waiting: n(counts.waiting), excluded: n(counts.excluded) } : null,
  }
}

export async function fetchTurboSettings(): Promise<TurboSettings> {
  return toTurboSettings(await rawTransport.request('GET', '/settings/turbo'))
}

export async function updateTurboSettings(partial: { enabled?: boolean; skip_identities?: string[] }): Promise<TurboSettings> {
  return toTurboSettings(await rawTransport.request('PUT', '/settings/turbo', partial))
}
