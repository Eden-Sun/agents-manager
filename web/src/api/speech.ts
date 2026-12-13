import { MOCK_MODE, rawTransport } from './index'
import { ApiError } from './types'

export interface VoiceOutputSettings {
  enabled: boolean
  available: boolean
  unavailable_reason: string | null
  voice: string
  model: string
  speed: number
  voices: string[]
  models: string[]
  min_speed: number
  max_speed: number
  max_chars: number
}

export interface VoiceOutputPatch {
  enabled?: boolean
  voice?: string
  model?: string
  speed?: number
}

export interface SpeechAudio {
  blob: Blob
  truncated: boolean
}

const rec = (v: unknown): Record<string, unknown> => (typeof v === 'object' && v !== null ? (v as Record<string, unknown>) : {})
const strs = (v: unknown): string[] => (Array.isArray(v) ? v.filter((x): x is string => typeof x === 'string') : [])
const num = (v: unknown, d: number): number => (typeof v === 'number' && Number.isFinite(v) ? v : d)

export function parseVoiceOutputSettings(raw: unknown): VoiceOutputSettings | null {
  if (typeof raw !== 'object' || raw === null) return null
  const o = rec(raw)
  return {
    enabled: o.enabled === true,
    available: o.available === true,
    unavailable_reason: typeof o.unavailable_reason === 'string' ? o.unavailable_reason : null,
    voice: typeof o.voice === 'string' ? o.voice : '',
    model: typeof o.model === 'string' ? o.model : '',
    speed: num(o.speed, 1),
    voices: strs(o.voices),
    models: strs(o.models),
    min_speed: num(o.min_speed, 0.25),
    max_speed: num(o.max_speed, 4),
    max_chars: num(o.max_chars, 2000),
  }
}

let mockSettings: VoiceOutputSettings = {
  enabled: true,
  available: true,
  unavailable_reason: null,
  voice: 'coral',
  model: 'gpt-4o-mini-tts',
  speed: 1,
  voices: ['alloy', 'ash', 'ballad', 'coral', 'echo', 'fable', 'nova', 'onyx', 'sage', 'shimmer', 'verse'],
  models: ['gpt-4o-mini-tts', 'tts-1', 'tts-1-hd'],
  min_speed: 0.25,
  max_speed: 4,
  max_chars: 2000,
}

export async function fetchVoiceOutputSettings(): Promise<VoiceOutputSettings | null> {
  if (MOCK_MODE) return mockSettings
  return parseVoiceOutputSettings(await rawTransport.request('GET', '/voice-output/settings'))
}

export async function saveVoiceOutputSettings(patch: VoiceOutputPatch): Promise<VoiceOutputSettings | null> {
  if (MOCK_MODE) {
    mockSettings = { ...mockSettings, ...patch }
    return mockSettings
  }
  return parseVoiceOutputSettings(await rawTransport.request('PUT', '/voice-output/settings', patch))
}

export function silentWav(ms: number): Blob {
  const rate = 8000
  const samples = Math.max(1, Math.round((rate * ms) / 1000))
  const buf = new ArrayBuffer(44 + samples)
  const v = new DataView(buf)
  const ascii = (at: number, s: string) => [...s].forEach((c, i) => v.setUint8(at + i, c.charCodeAt(0)))
  ascii(0, 'RIFF')
  v.setUint32(4, 36 + samples, true)
  ascii(8, 'WAVEfmt ')
  v.setUint32(16, 16, true)
  v.setUint16(20, 1, true)
  v.setUint16(22, 1, true)
  v.setUint32(24, rate, true)
  v.setUint32(28, rate, true)
  v.setUint16(32, 1, true)
  v.setUint16(34, 8, true)
  ascii(36, 'data')
  v.setUint32(40, samples, true)
  new Uint8Array(buf, 44).fill(128)
  return new Blob([buf], { type: 'audio/wav' })
}

export async function fetchSpeech(messageId: string, signal?: AbortSignal): Promise<SpeechAudio> {
  if (MOCK_MODE) return { blob: silentWav(1500), truncated: false }
  const post = rawTransport.postBlob
  if (!post) throw new ApiError(503, { error: 'speech_disabled', reason: 'speech_disabled' }, 'no blob transport')
  const { blob, headers } = await post(`/messages/${encodeURIComponent(messageId)}/speech`, signal)
  return { blob, truncated: headers.get('X-Speech-Truncated') === 'true' }
}
