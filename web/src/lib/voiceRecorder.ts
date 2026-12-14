import { MOCK_MODE } from '../api'
import { browserVoiceSupport, pickVoiceMime, type VoiceSupport } from './voiceInput'

export interface VoiceRecorder {
  stop: () => Promise<Blob>
  cancel: () => void
  mime?: string
}

export type StartRecorder = (onInterrupt: () => void, onChunk?: (chunk: Blob) => void) => Promise<VoiceRecorder>

export const startBrowserRecorder: StartRecorder = async (onInterrupt, onChunk) => {
  const stream = await navigator.mediaDevices.getUserMedia({ audio: true })
  const stopTracks = () => stream.getTracks().forEach((track) => track.stop())
  let rec: MediaRecorder
  let mime = ''
  try {
    mime = pickVoiceMime((m) => MediaRecorder.isTypeSupported(m))
    rec = new MediaRecorder(stream, mime ? { mimeType: mime } : undefined)
  } catch (e) {
    stopTracks()
    throw e
  }
  const chunks: Blob[] = []
  let ended = false
  const stopped = new Promise<void>((resolve) => rec.addEventListener('stop', () => resolve(), { once: true }))
  rec.ondataavailable = (e) => {
    if (e.data.size > 0) {
      chunks.push(e.data)
      onChunk?.(e.data)
    }
  }
  const interrupt = () => {
    if (ended) return
    ended = true
    chunks.length = 0
    if (rec.state !== 'inactive') rec.stop()
    stopTracks()
    onInterrupt()
  }
  rec.onerror = interrupt
  stream.getAudioTracks().forEach((track) => track.addEventListener('ended', interrupt, { once: true }))
  try {
    rec.start(250)
  } catch (e) {
    stopTracks()
    throw e
  }
  return {
    mime: rec.mimeType || mime || undefined,
    async stop() {
      ended = true
      if (rec.state !== 'inactive') rec.stop()
      await stopped
      stopTracks()
      return new Blob(chunks, { type: rec.mimeType || mime || 'audio/webm' })
    },
    cancel() {
      ended = true
      chunks.length = 0
      if (rec.state !== 'inactive') rec.stop()
      stopTracks()
    },
  }
}

const startMockRecorder: StartRecorder = async () => {
  if (MOCK_VOICE_FLAG === 'denied') throw Object.assign(new Error('Permission denied'), { name: 'NotAllowedError' })
  return {
    mime: 'audio/webm;codecs=opus',
    stop: async () => new Blob([new Uint8Array(2048)], { type: 'audio/webm;codecs=opus' }),
    cancel: () => undefined,
  }
}

export const MOCK_VOICE_FLAG: string | null = MOCK_MODE && typeof location !== 'undefined' ? new URLSearchParams(location.search).get('mockVoice') : null

export const startRecorder: StartRecorder = MOCK_MODE ? startMockRecorder : startBrowserRecorder

export function currentVoiceSupport(): VoiceSupport {
  if (MOCK_MODE) {
    const flag = MOCK_VOICE_FLAG
    return flag === 'insecure' ? 'insecure' : flag === 'unsupported' ? 'unsupported' : 'ok'
  }
  return browserVoiceSupport()
}
