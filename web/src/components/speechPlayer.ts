import { create } from 'zustand'
import { fetchSpeech, fetchVoiceOutputSettings, silentWav, type VoiceOutputSettings } from '../api/speech'

export type SpeechEnd = 'ended' | 'stopped' | 'failed'

export interface SpeechSnap {
  messageId: string | null
  phase: 'idle' | 'loading' | 'playing'
  truncated: boolean
  error: unknown
}

export const useSpeech = create<SpeechSnap>(() => ({ messageId: null, phase: 'idle', truncated: false, error: null }))

export const useVoiceOutput = create<{ settings: VoiceOutputSettings | null; loaded: boolean }>(() => ({ settings: null, loaded: false }))

let loading: Promise<void> | null = null

export function loadVoiceOutput(force = false): Promise<void> {
  if (loading && !force) return loading
  loading = fetchVoiceOutputSettings().then(
    (settings) => useVoiceOutput.setState({ settings, loaded: true }),
    () => useVoiceOutput.setState({ settings: null, loaded: true }),
  )
  return loading
}

export function setVoiceOutput(settings: VoiceOutputSettings | null) {
  useVoiceOutput.setState({ settings, loaded: true })
}

export function voiceOutputOn(s: VoiceOutputSettings | null): boolean {
  return Boolean(s?.available && s.enabled)
}

const CACHE_LIMIT = 12
const urls = new Map<string, { url: string; truncated: boolean }>()
let audio: HTMLAudioElement | null = null
let unlocked = false
let current: { abort: AbortController; finish: (end: SpeechEnd) => void } | null = null

function element(): HTMLAudioElement {
  audio ??= new Audio()
  return audio
}

export function unlockSpeech() {
  if (unlocked || typeof Audio === 'undefined') return
  unlocked = true
  const el = element()
  const url = URL.createObjectURL(silentWav(50))
  el.src = url
  void el.play().then(
    () => el.pause(),
    () => {
      unlocked = false
    },
  ).finally(() => URL.revokeObjectURL(url))
}

function remember(id: string, entry: { url: string; truncated: boolean }) {
  urls.set(id, entry)
  while (urls.size > CACHE_LIMIT) {
    const [oldest, old] = urls.entries().next().value as [string, { url: string }]
    URL.revokeObjectURL(old.url)
    urls.delete(oldest)
  }
}

export function stopSpeaking() {
  current?.finish('stopped')
}

export function speak(messageId: string): Promise<SpeechEnd> {
  stopSpeaking()
  const abort = new AbortController()
  return new Promise<SpeechEnd>((resolve) => {
    const el = element()
    let done = false
    const finish = (end: SpeechEnd, error: unknown = null) => {
      if (done) return
      done = true
      abort.abort()
      el.onended = null
      el.onerror = null
      el.pause()
      if (current?.abort === abort) current = null
      useSpeech.setState({ messageId: null, phase: 'idle', truncated: false, error: end === 'failed' ? error : null })
      resolve(end)
    }
    current = { abort, finish }
    useSpeech.setState({ messageId, phase: 'loading', truncated: false, error: null })
    const cached = urls.get(messageId)
    const ready = cached
      ? Promise.resolve(cached)
      : fetchSpeech(messageId, abort.signal).then((a) => {
          const entry = { url: URL.createObjectURL(a.blob), truncated: a.truncated }
          remember(messageId, entry)
          return entry
        })
    ready.then(
      (entry) => {
        if (done) return
        el.onended = () => finish('ended')
        el.onerror = () => finish('failed', new Error('audio_error'))
        el.src = entry.url
        useSpeech.setState({ messageId, phase: 'playing', truncated: entry.truncated, error: null })
        void el.play().catch((e: unknown) => finish('failed', e))
      },
      (e: unknown) => finish(abort.signal.aborted ? 'stopped' : 'failed', e),
    )
  })
}
