import { float32ToPcm16 } from './voiceRecorder'

export const VOICE_CALL_SAMPLE_RATE = 24_000
export const VOICE_CALL_FRAME_SAMPLES = 480
export const VOICE_CALL_FRAME_BYTES = VOICE_CALL_FRAME_SAMPLES * 2
export const VOICE_CALL_MAX_BUFFERED_BYTES = VOICE_CALL_FRAME_BYTES * 10
export const VOICE_CALL_MAX_PLAYBACK_SECS = 0.2

export function int16ToS16leBuffer(samples: Int16Array): ArrayBuffer {
  const buf = new ArrayBuffer(samples.length * 2)
  const view = new DataView(buf)
  for (let i = 0; i < samples.length; i++) {
    view.setInt16(i * 2, samples[i], true)
  }
  return buf
}

export function s16leBufferToFloat32(buf: ArrayBuffer): Float32Array {
  const count = Math.floor(buf.byteLength / 2)
  const view = new DataView(buf)
  const out = new Float32Array(count)
  for (let i = 0; i < count; i++) {
    out[i] = view.getInt16(i * 2, true) / 32768
  }
  return out
}

export class FrameChunker {
  private pending = new Int16Array(0)

  push(samples: Int16Array, onFrame: (frame: ArrayBuffer) => void): void {
    if (samples.length === 0) return
    const merged = new Int16Array(this.pending.length + samples.length)
    merged.set(this.pending)
    merged.set(samples, this.pending.length)
    let offset = 0
    while (merged.length - offset >= VOICE_CALL_FRAME_SAMPLES) {
      onFrame(int16ToS16leBuffer(merged.subarray(offset, offset + VOICE_CALL_FRAME_SAMPLES)))
      offset += VOICE_CALL_FRAME_SAMPLES
    }
    this.pending = offset > 0 ? merged.slice(offset) : merged
  }

  clear(): void {
    this.pending = new Int16Array(0)
  }
}

export interface VoiceCallAudio {
  play: (frame: ArrayBuffer) => void
  stop: () => void
}

export type StartCallAudio = (opts: {
  onFrame: (frame: ArrayBuffer) => void
  onInterrupt: () => void
}) => Promise<VoiceCallAudio>

export const startBrowserCallAudio: StartCallAudio = async ({ onFrame, onInterrupt }) => {
  const stream = await navigator.mediaDevices.getUserMedia({
    audio: {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
      channelCount: 1,
    },
  })
  const stopTracks = () => stream.getTracks().forEach((track) => track.stop())
  const AC =
    globalThis.AudioContext ??
    (globalThis as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
  if (!AC) {
    stopTracks()
    throw Object.assign(new Error('AudioContext unsupported'), { name: 'NotSupportedError' })
  }
  let ctx: AudioContext
  try {
    ctx = new AC({ sampleRate: VOICE_CALL_SAMPLE_RATE })
  } catch {
    try {
      ctx = new AC()
    } catch (e) {
      stopTracks()
      throw e
    }
  }
  const source = ctx.createMediaStreamSource(stream)
  const processor = ctx.createScriptProcessor(1024, 1, 1)
  const sink = ctx.createGain()
  sink.gain.value = 0
  const chunker = new FrameChunker()
  let closed = false
  let nextPlayAt = 0
  const queuedNodes: AudioBufferSourceNode[] = []

  const dropOldPlayback = () => {
    while (queuedNodes.length > 0 && nextPlayAt - ctx.currentTime > VOICE_CALL_MAX_PLAYBACK_SECS) {
      const oldest = queuedNodes.shift()
      try {
        oldest?.stop()
      } catch {
      }
      nextPlayAt = Math.max(ctx.currentTime, nextPlayAt - VOICE_CALL_FRAME_SAMPLES / VOICE_CALL_SAMPLE_RATE)
    }
  }

  processor.onaudioprocess = (ev) => {
    if (closed) return
    const pcm = float32ToPcm16(ev.inputBuffer.getChannelData(0), ctx.sampleRate, VOICE_CALL_SAMPLE_RATE)
    chunker.push(pcm, onFrame)
  }

  source.connect(processor)
  processor.connect(sink)
  sink.connect(ctx.destination)
  void ctx.resume().catch(() => undefined)

  const handleInterrupt = () => {
    if (closed) return
    stop()
    onInterrupt()
  }
  stream.getAudioTracks().forEach((track) => track.addEventListener('ended', handleInterrupt, { once: true }))

  const stop = () => {
    if (closed) return
    closed = true
    processor.onaudioprocess = null
    chunker.clear()
    for (const node of queuedNodes.splice(0)) {
      try {
        node.stop()
      } catch {
      }
    }
    try {
      source.disconnect()
    } catch {
    }
    try {
      processor.disconnect()
    } catch {
    }
    try {
      sink.disconnect()
    } catch {
    }
    stopTracks()
    void ctx.close().catch(() => undefined)
  }

  return {
    play(frame: ArrayBuffer) {
      if (closed || frame.byteLength < 2) return
      const floats = s16leBufferToFloat32(frame)
      if (floats.length === 0) return
      dropOldPlayback()
      const audioBuf = ctx.createBuffer(1, floats.length, VOICE_CALL_SAMPLE_RATE)
      audioBuf.copyToChannel(floats as Float32Array<ArrayBuffer>, 0)
      const node = ctx.createBufferSource()
      node.buffer = audioBuf
      node.connect(ctx.destination)
      const now = ctx.currentTime
      if (nextPlayAt < now || nextPlayAt - now > VOICE_CALL_MAX_PLAYBACK_SECS) {
        nextPlayAt = now + 0.02
      }
      node.onended = () => {
        const idx = queuedNodes.indexOf(node)
        if (idx >= 0) queuedNodes.splice(idx, 1)
      }
      queuedNodes.push(node)
      node.start(nextPlayAt)
      nextPlayAt += audioBuf.duration
    },
    stop,
  }
}
