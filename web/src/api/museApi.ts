import { t } from '../lib/i18n'
import { rawTransport } from './index'
import { judgeApiMissing } from './judge'

export interface MuseApiSettings {
  enabled: boolean
  key_file: string
  key_present: boolean
  key_error: string | null
  auto_stop: boolean
  stop_at: string
  auto_stop_due: boolean
  default_stop_at: string
  count_since: string | null
  spent_microusd: number | null
  hide_quota_chip?: boolean
}

export interface MuseApiPatch {
  enabled?: boolean
  key_file?: string
  auto_stop?: boolean
  stop_at?: string
  reset_count?: boolean
  hide_quota_chip?: boolean
}

const rec = (v: unknown): Record<string, unknown> => (typeof v === 'object' && v !== null ? (v as Record<string, unknown>) : {})

export function parseMuseApiSettings(raw: unknown): MuseApiSettings | null {
  if (typeof raw !== 'object' || raw === null) return null
  const o = rec(raw)
  return {
    enabled: o.enabled === true,
    key_file: typeof o.key_file === 'string' ? o.key_file : '',
    key_present: o.key_present === true,
    key_error: typeof o.key_error === 'string' ? o.key_error : null,
    auto_stop: o.auto_stop !== false,
    stop_at: typeof o.stop_at === 'string' ? o.stop_at : '',
    auto_stop_due: o.auto_stop_due === true,
    default_stop_at: typeof o.default_stop_at === 'string' ? o.default_stop_at : '',
    count_since: typeof o.count_since === 'string' && o.count_since !== '' ? o.count_since : null,
    spent_microusd: typeof o.spent_microusd === 'number' ? o.spent_microusd : null,
    hide_quota_chip: o.hide_quota_chip === true,
  }
}

let mockState: MuseApiSettings | null = null
const mockStateOf = (): MuseApiSettings =>
  (mockState ??= { enabled: true, key_file: '~/.config/agents-manager/meta-api-key', key_present: true, key_error: null, auto_stop: true, stop_at: '2026-12-16T15:59:00+08:00', auto_stop_due: false, default_stop_at: '2026-12-16T15:59:00+08:00', count_since: null, spent_microusd: 0, hide_quota_chip: false })

export async function fetchMuseApiSettings(): Promise<MuseApiSettings | null> {
  if (rawTransport.mock) return mockStateOf()
  try {
    return parseMuseApiSettings(await rawTransport.request('GET', '/muse-api/settings'))
  } catch (e) {
    if (judgeApiMissing(e)) return null
    throw e
  }
}

export type MuseApiSaveResult = { ok: true; settings: MuseApiSettings } | { ok: false; message: string }

export async function saveMuseApiSettings(patch: MuseApiPatch): Promise<MuseApiSaveResult> {
  if (rawTransport.mock) {
    const cur = mockStateOf()
    mockState = {
      ...cur,
      enabled: patch.enabled ?? cur.enabled,
      key_file: patch.key_file ?? cur.key_file,
      auto_stop: patch.auto_stop ?? cur.auto_stop,
      stop_at: patch.stop_at ?? cur.stop_at,
      count_since: patch.reset_count ? new Date().toISOString() : cur.count_since,
      hide_quota_chip: patch.hide_quota_chip ?? cur.hide_quota_chip,
    }
    return { ok: true, settings: mockState }
  }
  try {
    const raw = await rawTransport.request('PUT', '/muse-api/settings', patch)
    const settings = parseMuseApiSettings(raw)
    return settings ? { ok: true, settings } : { ok: false, message: t('回應格式不認得') }
  } catch (e) {
    return { ok: false, message: e instanceof Error ? e.message : String(e) }
  }
}
