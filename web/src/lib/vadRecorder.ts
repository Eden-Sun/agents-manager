import { MOCK_MODE } from '../api'
import { pickVoiceMime } from './voiceInput'
import { rmsLevel, vadInit, vadStep, type VadVerdict } from './voiceVad'

export interface VadRecorder {
  stop: () => Promise<Blob>
  cancel: () => void
}

export interface VadHandlers {
  onVerdict: (verdict: Exclude<VadVerdict, null>) => void
  onInterrupt: () => void
}

export type StartVadRecorder = (h: VadHandlers) => Promise<VadRecorder>

const TICK_MS = 100

type AudioContextCtor = typeof AudioContext

function audioContextCtor(): AudioContextCtor | null {
  const w = window as unknown as { AudioContext?: AudioContextCtor; webkitAudioContext?: AudioContextCtor }
  return w.AudioContext ?? w.webkitAudioContext ?? null
}

export const startBrowserVadRecorder: StartVadRecorder = async ({ onVerdict, onInterrupt }) => {
  const stream = await navigator.mediaDevices.getUserMedia({ audio: { echoCancellation: true, noiseSuppression: true } })
  const stopTracks = () => stream.getTracks().forEach((track) => track.stop())
  const Ctor = audioContextCtor()
  let rec: MediaRecorder
  let ctx: AudioContext | null = null
  let mime = ''
  try {
    mime = pickVoiceMime((m) => MediaRecorder.isTypeSupported(m))
    rec = new MediaRecorder(stream, mime ? { mimeType: mime } : undefined)
    if (Ctor) ctx = new Ctor()
  } catch (e) {
    stopTracks()
    throw e
  }
  const analyser = ctx?.createAnalyser() ?? null
  if (ctx && analyser) {
    analyser.fftSize = 2048
    ctx.createMediaStreamSource(stream).connect(analyser)
    void ctx.resume().catch(() => undefined)
  }
  const buf = new Float32Array(analyser?.fftSize ?? 0)
  const chunks: Blob[] = []
  let ended = false
  let vad = vadInit(performance.now())
  const stopped = new Promise<void>((resolve) => rec.addEventListener('stop', () => resolve(), { once: true }))
  rec.ondataavailable = (e) => {
    if (e.data.size > 0) chunks.push(e.data)
  }
  const teardown = () => {
    clearInterval(timer)
    stopTracks()
    void ctx?.close().catch(() => undefined)
  }
  const timer = setInterval(() => {
    if (ended || !analyser) return
    analyser.getFloatTimeDomainData(buf)
    const out = vadStep(vad, rmsLevel(buf), performance.now())
    vad = out.state
    if (out.verdict) {
      clearInterval(timer)
      onVerdict(out.verdict)
    }
  }, TICK_MS)
  const interrupt = () => {
    if (ended) return
    ended = true
    chunks.length = 0
    if (rec.state !== 'inactive') rec.stop()
    teardown()
    onInterrupt()
  }
  rec.onerror = interrupt
  stream.getAudioTracks().forEach((track) => track.addEventListener('ended', interrupt, { once: true }))
  try {
    rec.start(1000)
  } catch (e) {
    teardown()
    throw e
  }
  return {
    async stop() {
      ended = true
      if (rec.state !== 'inactive') rec.stop()
      await stopped
      teardown()
      return new Blob(chunks, { type: rec.mimeType || mime || 'audio/webm' })
    },
    cancel() {
      ended = true
      chunks.length = 0
      if (rec.state !== 'inactive') rec.stop()
      teardown()
    },
  }
}

const startMockVadRecorder: StartVadRecorder = async ({ onVerdict }) => {
  const timer = setTimeout(() => onVerdict('speech-end'), 1500)
  return {
    stop: async () => {
      clearTimeout(timer)
      return new Blob([new Uint8Array(2048)], { type: 'audio/webm;codecs=opus' })
    },
    cancel: () => clearTimeout(timer),
  }
}

export const startVadRecorder: StartVadRecorder = MOCK_MODE ? startMockVadRecorder : startBrowserVadRecorder
