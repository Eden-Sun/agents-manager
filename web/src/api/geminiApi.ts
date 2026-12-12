import { t } from '../lib/i18n'
import { rawTransport } from './index'
import { judgeApiMissing } from './judge'

export interface GeminiApiSettings {
  enabled: boolean
  key_file: string
  key_present: boolean
  key_error: string | null
  spent_month_usd: number
  credit_exhausted: boolean
  credit_exhausted_since: string | null
  models: string[]
  efforts: string[]
}

export interface GeminiApiPatch {
  enabled?: boolean
  key_file?: string
}

const rec = (v: unknown): Record<string, unknown> => (typeof v === 'object' && v !== null ? (v as Record<string, unknown>) : {})
const num = (v: unknown): number => (typeof v === 'number' && Number.isFinite(v) ? v : 0)
const strs = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [])

export function parseGeminiApiSettings(raw: unknown): GeminiApiSettings | null {
  if (typeof raw !== 'object' || raw === null) return null
  const o = rec(raw)
  return {
    enabled: o.enabled === true,
    key_file: typeof o.key_file === 'string' ? o.key_file : '',
    key_present: o.key_present === true,
    key_error: typeof o.key_error === 'string' ? o.key_error : null,
    spent_month_usd: num(o.spent_month_usd),
    credit_exhausted: o.credit_exhausted === true,
    credit_exhausted_since: typeof o.credit_exhausted_since === 'string' ? o.credit_exhausted_since : null,
    models: strs(o.models),
    efforts: strs(o.efforts),
  }
}

let mockState: GeminiApiSettings | null = null
const mockStateOf = (): GeminiApiSettings =>
  (mockState ??= { enabled: false, key_file: '~/.config/agents-manager/gemini-api-key', key_present: false, key_error: 'key file unreadable', spent_month_usd: 0.0042, credit_exhausted: false, credit_exhausted_since: null, models: ['gemini-3.8-flash', 'gemini-4-hydrogen'], efforts: ['low', 'medium', 'high'] })

export async function fetchGeminiApiSettings(): Promise<GeminiApiSettings | null> {
  if (rawTransport.mock) return mockStateOf()
  try {
    return parseGeminiApiSettings(await rawTransport.request('GET', '/gemini-api/settings'))
  } catch (e) {
    if (judgeApiMissing(e)) return null
    throw e
  }
}

export type GeminiApiSaveResult = { ok: true; settings: GeminiApiSettings } | { ok: false; message: string }

export async function saveGeminiApiSettings(patch: GeminiApiPatch): Promise<GeminiApiSaveResult> {
  if (rawTransport.mock) {
    const cur = mockStateOf()
    if (patch.enabled === true && !cur.enabled && !cur.key_present) return { ok: false, message: t('還沒有可用的 Gemini key（先把 key 放進 key 檔）。') }
    mockState = {
      ...cur,
      enabled: patch.enabled ?? cur.enabled,
      key_file: patch.key_file ?? cur.key_file,
    }
    return { ok: true, settings: mockState }
  }
  try {
    const raw = await rawTransport.request('PUT', '/gemini-api/settings', patch)
    const settings = parseGeminiApiSettings(raw)
    return settings ? { ok: true, settings } : { ok: false, message: t('回應格式不認得') }
  } catch (e) {
    return { ok: false, message: e instanceof Error ? e.message : String(e) }
  }
}
