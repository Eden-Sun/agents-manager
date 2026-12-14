import { MOCK_MODE } from '../api'
import { browserVoiceSupport, pickVoiceMime, type VoiceSupport } from './voiceInput'

export interface VoiceRecorder {
  stop: () => Promise<Blob>
  cancel: () => void
  mime?: string
  liveMime?: string
}

export const LIVE_PCM_MIME = 'audio/pcm;rate=16000'
export const LIVE_PCM_SAMPLE_RATE = 16000
const LIVE_PCM_CHUNK_SAMPLES = 4000

export function float32ToPcm16(input: Float32Array, inputRate: number, targetRate: number = LIVE_PCM_SAMPLE_RATE): Int16Array {
  const toPcm = (v: number) => {
    const clamped = Math.max(-1, Math.min(1, v))
    return Math.trunc(clamped < 0 ? clamped * 0x8000 : clamped * 0x7fff)
  }
  if (inputRate === targetRate) {
    const out = new Int16Array(input.length)
    for (let i = 0; i < input.length; i++) out[i] = toPcm(input[i])
    return out
  }
  const outLen = Math.round((input.length * targetRate) / inputRate)
  const out = new Int16Array(outLen)
  for (let i = 0; i < outLen; i++) {
    const pos = (i * inputRate) / targetRate
    const lo = Math.floor(pos)
    const hi = Math.min(lo + 1, input.length - 1)
    const frac = pos - lo
    out[i] = toPcm(input[lo] * (1 - frac) + input[hi] * frac)
  }
  return out
}

interface PcmTap {
  flush: () => void
  stop: () => void
}

function startPcmTap(stream: MediaStream, onChunk: (chunk: Blob) => void): PcmTap | null {
  const AC =
    globalThis.AudioContext ??
    (globalThis as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
  if (!AC) return null
  let ctx: AudioContext
  try {
    ctx = new AC()
  } catch {
    return null
  }
  const source = ctx.createMediaStreamSource(stream)
  const processor = ctx.createScriptProcessor(4096, 1, 1)
  const sink = ctx.createGain()
  sink.gain.value = 0
  let pending = new Int16Array(0)
  let closed = false
  const emit = (samples: Int16Array) => {
    if (samples.length > 0) {
      const buf = new ArrayBuffer(samples.byteLength)
      new Uint8Array(buf).set(new Uint8Array(samples.buffer, samples.byteOffset, samples.byteLength))
      onChunk(new Blob([buf], { type: LIVE_PCM_MIME }))
    }
  }
  const flush = () => {
    if (pending.length > 0) {
      emit(pending)
      pending = new Int16Array(0)
    }
  }
  processor.onaudioprocess = (e) => {
    if (closed) return
    const converted = float32ToPcm16(e.inputBuffer.getChannelData(0), ctx.sampleRate)
    const merged = new Int16Array(pending.length + converted.length)
    merged.set(pending)
    merged.set(converted, pending.length)
    pending = merged
    while (pending.length >= LIVE_PCM_CHUNK_SAMPLES) {
      emit(pending.subarray(0, LIVE_PCM_CHUNK_SAMPLES))
      pending = pending.slice(LIVE_PCM_CHUNK_SAMPLES)
    }
  }
  source.connect(processor)
  processor.connect(sink)
  sink.connect(ctx.destination)
  void ctx.resume().catch(() => undefined)
  return {
    flush,
    stop() {
      if (closed) return
      closed = true
      processor.onaudioprocess = null
      try {
        source.disconnect()
      } catch {
        //
      }
      try {
        processor.disconnect()
      } catch {
        //
      }
      try {
        sink.disconnect()
      } catch {
        //
      }
      void ctx.close().catch(() => undefined)
    },
  }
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
  const tap = onChunk ? startPcmTap(stream, onChunk) : null
  const chunks: Blob[] = []
  let ended = false
  const stopped = new Promise<void>((resolve) => rec.addEventListener('stop', () => resolve(), { once: true }))
  rec.ondataavailable = (e) => {
    if (e.data.size > 0) chunks.push(e.data)
  }
  const interrupt = () => {
    if (ended) return
    ended = true
    chunks.length = 0
    tap?.stop()
    if (rec.state !== 'inactive') rec.stop()
    stopTracks()
    onInterrupt()
  }
  rec.onerror = interrupt
  stream.getAudioTracks().forEach((track) => track.addEventListener('ended', interrupt, { once: true }))
  try {
    rec.start(250)
  } catch (e) {
    tap?.stop()
    stopTracks()
    throw e
  }
  return {
    mime: rec.mimeType || mime || undefined,
    liveMime: tap ? LIVE_PCM_MIME : undefined,
    async stop() {
      ended = true
      tap?.flush()
      if (rec.state !== 'inactive') rec.stop()
      await stopped
      tap?.stop()
      stopTracks()
      return new Blob(chunks, { type: rec.mimeType || mime || 'audio/webm' })
    },
    cancel() {
      ended = true
      chunks.length = 0
      tap?.stop()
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
