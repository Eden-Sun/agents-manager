import { MOCK_MODE, rawTransport } from './index'
import { ApiError } from './types'
import { voiceFileName } from '../lib/voiceInput'
import { MOCK_VOICE_FLAG } from '../lib/voiceRecorder'

export interface VoiceTranscript {
  text: string
  model?: string
  fallbackReason?: string
}

export type Transcribe = (botId: string, audio: Blob, requestId: string, signal: AbortSignal, durationMs?: number) => Promise<VoiceTranscript>

const httpTranscribe: Transcribe = async (botId, audio, requestId, signal, durationMs) => {
  const form = new FormData()
  form.append('request_id', requestId)
  if (durationMs !== undefined && Number.isFinite(durationMs) && durationMs > 0) form.append('duration_ms', String(Math.round(durationMs)))
  form.append('audio', audio, voiceFileName(audio.type))
  const raw = await rawTransport.request('POST', `/bots/${encodeURIComponent(botId)}/voice/transcriptions`, form, signal)
  const obj = raw && typeof raw === 'object' ? (raw as { text?: unknown; model?: unknown }) : null
  const text = typeof obj?.text === 'string' ? obj.text : ''
  const model = typeof obj?.model === 'string' && obj.model.trim() ? obj.model.trim() : undefined
  return model ? { text, model } : { text }
}

const MOCK_TEXT = '幫我看一下 herdr 的 pane 狀態，然後跑 SQLite 的 migration 測試'

const mockTranscribe: Transcribe = (_botId, audio, _requestId, signal) =>
  new Promise((resolve, reject) => {
    const flag = MOCK_VOICE_FLAG
    const timer = setTimeout(() => {
      if (flag === 'fail') reject(new ApiError(502, { error: 'transcription_upstream_error', reason: 'transcription_upstream_error' }, 'mock'))
      else resolve({ text: flag === 'empty' || audio.size === 0 ? '' : MOCK_TEXT })
    }, flag === 'slow' ? 60_000 : 1200)
    signal.addEventListener('abort', () => {
      clearTimeout(timer)
      reject(Object.assign(new Error('aborted'), { name: 'AbortError' }))
    }, { once: true })
  })

export const transcribeVoice: Transcribe = MOCK_MODE ? mockTranscribe : httpTranscribe
