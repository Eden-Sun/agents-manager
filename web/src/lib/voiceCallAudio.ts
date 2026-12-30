import { float32ToPcm16 } from './voiceRecorder'

export const VOICE_CALL_SAMPLE_RATE = 24_000
export const VOICE_CALL_FRAME_SAMPLES = 480
export const VOICE_CALL_FRAME_BYTES = VOICE_CALL_FRAME_SAMPLES * 2
export const VOICE_CALL_MAX_BUFFERED_BYTES = VOICE_CALL_FRAME_BYTES * 10
export const VOICE_CALL_START_BUFFER_SECS = 0.07
export const VOICE_CALL_MAX_PLAYBACK_SECS = 0.2
export const VOICE_CALL_RESUME_WAIT_MS = 1_500

export function waitForRunningContext(
  ctx: { readonly state: string; resume(): Promise<void> },
  waitMs = VOICE_CALL_RESUME_WAIT_MS,
): Promise<boolean> {
  return new Promise<boolean>((resolve) => {
    const timer = setTimeout(() => resolve(ctx.state === 'running'), waitMs)
    Promise.resolve()
      .then(() => ctx.resume())
      .then(
        () => {
          clearTimeout(timer)
          resolve(ctx.state === 'running')
        },
        () => {
          clearTimeout(timer)
          resolve(false)
        },
      )
  })
}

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

export interface VoiceScheduled {
  inMs: number
  dropped: () => boolean
  started: () => boolean
}

export interface VoiceCallAudio {
  play: (frame: ArrayBuffer) => VoiceScheduled | void
  connected?: () => void
  ready?: () => Promise<boolean>
  stop: () => void
}

export interface CallAudioDeps {
  getUserMedia?: (constraints: MediaStreamConstraints) => Promise<MediaStream>
  AudioContextCtor?: typeof AudioContext
}

export type StartCallAudio = (opts: {
  onFrame: (frame: ArrayBuffer) => void
  onInterrupt: () => void
}) => Promise<VoiceCallAudio>

interface ScheduledNode {
  node: AudioBufferSourceNode
  start: number
  end: number
  dropped?: boolean
}

export function createCallPlayer(ctx: AudioContext): VoiceCallAudio {
  let closed = false
  let nextPlayAt = 0
  let queued: ScheduledNode[] = []

  const pruneFinished = (now: number) => {
    queued = queued.filter((item) => item.end > now)
  }

  const dropOverflow = (now: number) => {
    let playing: ScheduledNode | null = null
    for (const item of queued) {
      if (item.start <= now && item.end > now && !playing) {
        playing = item
      } else {
        item.dropped = item.start > now
        try {
          item.node.stop()
        } catch {
        }
      }
    }
    queued = playing ? [playing] : []
    nextPlayAt = playing ? playing.end : now + VOICE_CALL_START_BUFFER_SECS
  }

  return {
    play(frame: ArrayBuffer) {
      if (closed || frame.byteLength < 2) return
      const floats = s16leBufferToFloat32(frame)
      if (floats.length === 0) return
      const audioBuf = ctx.createBuffer(1, floats.length, VOICE_CALL_SAMPLE_RATE)
      audioBuf.copyToChannel(floats as Float32Array<ArrayBuffer>, 0)
      const now = ctx.currentTime
      pruneFinished(now)
      if (nextPlayAt <= now) {
        nextPlayAt = now + VOICE_CALL_START_BUFFER_SECS
      }
      if (nextPlayAt + audioBuf.duration > now + VOICE_CALL_MAX_PLAYBACK_SECS) {
        dropOverflow(now)
      }
      const start = nextPlayAt
      const end = start + audioBuf.duration
      const node = ctx.createBufferSource()
      node.buffer = audioBuf
      node.connect(ctx.destination)
      const entry: ScheduledNode = { node, start, end }
      node.onended = () => {
        const idx = queued.indexOf(entry)
        if (idx >= 0) queued.splice(idx, 1)
      }
      queued.push(entry)
      node.start(start)
      nextPlayAt = end
      if (ctx.state !== 'running') return
      const delay = Number.isFinite(ctx.outputLatency) && ctx.outputLatency > 0 ? ctx.outputLatency : 0
      return { inMs: (start - ctx.currentTime + delay) * 1000, dropped: () => entry.dropped === true, started: () => ctx.state === 'running' && ctx.currentTime >= start }
    },
    stop() {
      if (closed) return
      closed = true
      for (const item of queued.splice(0)) {
        item.dropped = item.start > ctx.currentTime
        try {
          item.node.stop()
        } catch {
        }
      }
    },
  }
}

const CONNECTED_NOTES = [
  { hz: 659.25, at: 0 },
  { hz: 987.77, at: 0.13 },
]

export function playConnectedSound(ctx: AudioContext): void {
  const from = ctx.currentTime + 0.02
  for (const { hz, at } of CONNECTED_NOTES) {
    const start = from + at
    const end = start + 0.22
    const osc = ctx.createOscillator()
    const gain = ctx.createGain()
    osc.frequency.value = hz
    gain.gain.setValueAtTime(0.0001, start)
    gain.gain.exponentialRampToValueAtTime(0.25, start + 0.015)
    gain.gain.exponentialRampToValueAtTime(0.0001, end)
    osc.connect(gain)
    gain.connect(ctx.destination)
    osc.onended = () => gain.disconnect()
    osc.start(start)
    osc.stop(end)
  }
}

function openContextAndSource(
  AC: typeof AudioContext,
  stream: MediaStream,
): { ctx: AudioContext; source: MediaStreamAudioSourceNode } {
  let ctx24: AudioContext | null = null
  try {
    ctx24 = new AC({ sampleRate: VOICE_CALL_SAMPLE_RATE })
    const source = ctx24.createMediaStreamSource(stream)
    return { ctx: ctx24, source }
  } catch {
    if (ctx24) void ctx24.close().catch(() => undefined)
  }
  const ctx = new AC()
  try {
    const source = ctx.createMediaStreamSource(stream)
    return { ctx, source }
  } catch (e) {
    void ctx.close().catch(() => undefined)
    throw e
  }
}

export async function createBrowserCallAudio(
  { onFrame, onInterrupt }: { onFrame: (frame: ArrayBuffer) => void; onInterrupt: () => void },
  deps: CallAudioDeps = {},
): Promise<VoiceCallAudio> {
  const getUserMedia = deps.getUserMedia ?? ((c) => navigator.mediaDevices.getUserMedia(c))
  const AC =
    deps.AudioContextCtor ??
    globalThis.AudioContext ??
    (globalThis as unknown as { webkitAudioContext?: typeof AudioContext }).webkitAudioContext
  const stream = await getUserMedia({
    audio: {
      echoCancellation: true,
      noiseSuppression: true,
      autoGainControl: true,
      channelCount: 1,
    },
  })
  const stopTracks = () => stream.getTracks().forEach((track) => track.stop())
  if (!AC) {
    stopTracks()
    throw Object.assign(new Error('AudioContext unsupported'), { name: 'NotSupportedError' })
  }

  let ctx: AudioContext | null = null
  let source: MediaStreamAudioSourceNode | null = null
  let processor: ScriptProcessorNode | null = null
  let sink: GainNode | null = null

  try {
    const opened = openContextAndSource(AC, stream)
    ctx = opened.ctx
    source = opened.source
    processor = ctx.createScriptProcessor(1024, 1, 1)
    sink = ctx.createGain()
    sink.gain.value = 0

    const chunker = new FrameChunker()
    const player = createCallPlayer(ctx)
    let closed = false

    processor.onaudioprocess = (ev) => {
      if (closed || !ctx) return
      const pcm = float32ToPcm16(ev.inputBuffer.getChannelData(0), ctx.sampleRate, VOICE_CALL_SAMPLE_RATE)
      chunker.push(pcm, onFrame)
    }

    source.connect(processor)
    processor.connect(sink)
    sink.connect(ctx.destination)
    const audioCtx = ctx
    void audioCtx.resume().catch(() => undefined)

    const stop = () => {
      if (closed) return
      closed = true
      if (processor) processor.onaudioprocess = null
      chunker.clear()
      player.stop()
      try {
        source?.disconnect()
      } catch {
      }
      try {
        processor?.disconnect()
      } catch {
      }
      try {
        sink?.disconnect()
      } catch {
      }
      stopTracks()
      if (ctx) void ctx.close().catch(() => undefined)
    }

    const handleInterrupt = () => {
      if (closed) return
      stop()
      onInterrupt()
    }
    stream.getAudioTracks().forEach((track) => track.addEventListener('ended', handleInterrupt, { once: true }))

    return {
      play: player.play,
      connected: () => {
        if (!closed && ctx) playConnectedSound(ctx)
      },
      ready: () => waitForRunningContext(audioCtx),
      stop,
    }
  } catch (e) {
    try {
      source?.disconnect()
    } catch {
    }
    try {
      processor?.disconnect()
    } catch {
    }
    try {
      sink?.disconnect()
    } catch {
    }
    stopTracks()
    if (ctx) void ctx.close().catch(() => undefined)
    throw e
  }
}

export const startBrowserCallAudio: StartCallAudio = (opts) => createBrowserCallAudio(opts)
