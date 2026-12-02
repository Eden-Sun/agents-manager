import { ApiError } from '../api/types'

export type VoiceSupport = 'ok' | 'insecure' | 'unsupported'

export const VOICE_MAX_MS = 60_000
export const VOICE_RESULT_KEEP_MS = 120_000

export const VOICE_MIME_CANDIDATES = ['audio/webm;codecs=opus', 'audio/mp4', 'audio/ogg;codecs=opus', 'audio/webm', 'audio/ogg'] as const

export function voiceSupport(env: { secure: boolean; getUserMedia: boolean; mediaRecorder: boolean }): VoiceSupport {
  if (!env.secure) return 'insecure'
  return env.getUserMedia && env.mediaRecorder ? 'ok' : 'unsupported'
}

export function browserVoiceSupport(): VoiceSupport {
  if (typeof window === 'undefined') return 'unsupported'
  return voiceSupport({
    secure: window.isSecureContext === true,
    getUserMedia: typeof navigator !== 'undefined' && typeof navigator.mediaDevices?.getUserMedia === 'function',
    mediaRecorder: typeof (window as { MediaRecorder?: unknown }).MediaRecorder === 'function',
  })
}

export function pickVoiceMime(isSupported: (mime: string) => boolean): string {
  for (const mime of VOICE_MIME_CANDIDATES) {
    try {
      if (isSupported(mime)) return mime
    } catch {
      continue
    }
  }
  return ''
}

export function voiceFileName(mime: string): string {
  const m = mime.toLowerCase()
  if (m.includes('mp4') || m.includes('aac') || m.includes('m4a')) return 'voice.m4a'
  if (m.includes('ogg')) return 'voice.ogg'
  return 'voice.webm'
}

export type MicFailure = 'denied' | 'no-device' | 'busy' | 'unsupported' | 'other'

export function micFailure(err: unknown): MicFailure {
  const name = err && typeof err === 'object' && 'name' in err ? String((err as { name: unknown }).name) : ''
  if (name === 'NotAllowedError' || name === 'SecurityError' || name === 'PermissionDeniedError') return 'denied'
  if (name === 'NotFoundError' || name === 'OverconstrainedError' || name === 'DevicesNotFoundError') return 'no-device'
  if (name === 'NotReadableError' || name === 'AbortError' || name === 'TrackStartError') return 'busy'
  if (name === 'NotSupportedError' || name === 'TypeError') return 'unsupported'
  return 'other'
}

export function spliceDraft(text: string, start: number, end: number, insert: string): { text: string; cursor: number } {
  const s = Math.max(0, Math.min(text.length, start))
  const e = Math.max(s, Math.min(text.length, end))
  return { text: text.slice(0, s) + insert + text.slice(e), cursor: s + insert.length }
}

export function formatElapsed(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000))
  return `${Math.floor(total / 60)}:${String(total % 60).padStart(2, '0')}`
}

export type VoiceRetry = 'same' | 'new' | null

export function voiceRetryFor(err: unknown): VoiceRetry {
  if (err instanceof ApiError) {
    if (err.status === 503) return null
    if (err.status === 408 || err.status === 429 || err.status >= 500) return 'new'
    return null
  }
  if (err && typeof err === 'object' && (err as { name?: unknown }).name === 'AbortError') return null
  return 'same'
}

export function newVoiceRequestId(): string {
  const c = (globalThis as { crypto?: { randomUUID?: () => string } }).crypto
  if (typeof c?.randomUUID === 'function') return c.randomUUID()
  return `v-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`
}

export type VoiceErrorView =
  | { kind: 'daemon-too-old' }
  | { kind: 'reason'; code: string; status: number }
  | { kind: 'unknown'; raw: string; status: number }
  | { kind: 'network' }

export function voiceErrorView(err: unknown): VoiceErrorView {
  if (!(err instanceof ApiError)) return { kind: 'network' }
  const reason = typeof err.body.reason === 'string' ? err.body.reason.trim() : ''
  if (err.status === 404 && (err.body.what === 'route' || !reason)) return { kind: 'daemon-too-old' }
  if (reason) return { kind: 'reason', code: reason, status: err.status }
  const raw = [err.body.error, err.body.what, err.body.message].find((v): v is string => typeof v === 'string' && v.trim() !== '')
  return { kind: 'unknown', raw: raw?.trim() || err.message, status: err.status }
}
