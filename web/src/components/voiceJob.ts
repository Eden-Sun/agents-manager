import { create } from 'zustand'
import type { DraftKey } from '../store/store'
import type { Transcribe } from '../api/voice'
import { newVoiceRequestId, voiceRetryFor, VOICE_RESULT_KEEP_MS, type VoiceRetry } from '../lib/voiceInput'

export interface VoiceSnap {
  botId: string
  key: DraftKey
  text: string
  start: number
  end: number
}

export type VoiceJob =
  | { phase: 'transcribing'; snap: VoiceSnap; autoStopped: boolean }
  | { phase: 'result'; snap: VoiceSnap; text: string; model?: string; fallbackReason?: string }
  | { phase: 'failed'; snap: VoiceSnap; error: unknown; retry: VoiceRetry }

export const useVoiceJob = create<{ job: VoiceJob | null }>(() => ({ job: null }))

let live: { abort: AbortController; blob: Blob; requestId: string; transcribe: Transcribe; autoStopped: boolean; durationMs?: number } | null = null
let releaseTimer: ReturnType<typeof setTimeout> | null = null

function release() {
  if (releaseTimer) clearTimeout(releaseTimer)
  releaseTimer = null
  live = null
}

function keepForRetry() {
  if (releaseTimer) clearTimeout(releaseTimer)
  releaseTimer = setTimeout(() => {
    live = null
    const job = useVoiceJob.getState().job
    if (job?.phase === 'failed') useVoiceJob.setState({ job: { ...job, retry: null } })
  }, VOICE_RESULT_KEEP_MS)
}

function run(snap: VoiceSnap) {
  const cur = live
  if (!cur) return
  const abort = new AbortController()
  cur.abort = abort
  useVoiceJob.setState({ job: { phase: 'transcribing', snap, autoStopped: cur.autoStopped } })
  cur.transcribe(snap.botId, cur.blob, cur.requestId, abort.signal, cur.durationMs).then(
    (res) => {
      if (live !== cur || abort.signal.aborted) return
      release()
      useVoiceJob.setState({ job: { phase: 'result', snap, text: res.text.trim(), model: res.model, fallbackReason: res.fallbackReason } })
    },
    (error: unknown) => {
      if (live !== cur || abort.signal.aborted) return
      const retry = voiceRetryFor(error)
      if (retry) keepForRetry()
      else release()
      useVoiceJob.setState({ job: { phase: 'failed', snap, error, retry } })
    },
  )
}

export function startTranscription(snap: VoiceSnap, blob: Blob, transcribe: Transcribe, autoStopped = false, durationMs?: number) {
  cancelTranscription()
  live = { abort: new AbortController(), blob, requestId: newVoiceRequestId(), transcribe, autoStopped, durationMs }
  run(snap)
}

export function retryTranscription() {
  const job = useVoiceJob.getState().job
  if (!live || job?.phase !== 'failed' || !job.retry) return
  if (releaseTimer) clearTimeout(releaseTimer)
  releaseTimer = null
  if (job.retry === 'new') live.requestId = newVoiceRequestId()
  live.autoStopped = false
  run(job.snap)
}

export function cancelTranscription() {
  live?.abort.abort()
  release()
  useVoiceJob.setState({ job: null })
}

export function clearVoiceJob() {
  const job = useVoiceJob.getState().job
  if (job?.phase === 'transcribing') return
  release()
  useVoiceJob.setState({ job: null })
}
