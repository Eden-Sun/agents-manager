export interface VadOpts {
  threshold: number
  floorRatio: number
  silenceMs: number
  minSpeechMs: number
  idleMs: number
  maxMs: number
  calibrateMs: number
  maxFloor: number
}

export const VAD_DEFAULTS: VadOpts = { threshold: 0.015, floorRatio: 3, silenceMs: 1300, minSpeechMs: 250, idleMs: 30_000, maxMs: 58_000, calibrateMs: 400, maxFloor: 0.02 }

export interface VadState {
  start: number
  last: number
  floor: number
  speechMs: number
  lastVoice: number | null
}

export type VadVerdict = 'speech-end' | 'no-speech' | 'too-long' | null

export function vadInit(now: number): VadState {
  return { start: now, last: now, floor: 0, speechMs: 0, lastVoice: null }
}

export function rmsLevel(samples: ArrayLike<number>): number {
  if (samples.length === 0) return 0
  let sum = 0
  for (let i = 0; i < samples.length; i++) sum += samples[i] * samples[i]
  return Math.sqrt(sum / samples.length)
}

export function vadStep(s: VadState, level: number, now: number, o: VadOpts = VAD_DEFAULTS): { state: VadState; verdict: VadVerdict } {
  const dt = Math.max(0, now - s.last)
  if (now - s.start <= o.calibrateMs) {
    const floor = Math.min(s.floor > 0 ? Math.min(s.floor, level) : level, o.maxFloor)
    return { state: { ...s, last: now, floor }, verdict: null }
  }
  const gate = Math.max(o.threshold, s.floor * o.floorRatio)
  const voiced = level > gate
  const floor = voiced ? s.floor : Math.min(s.floor * 0.9 + level * 0.1, o.maxFloor)
  const speechMs = voiced ? s.speechMs + dt : s.speechMs
  const lastVoice = voiced ? now : s.lastVoice
  const state: VadState = { start: s.start, last: now, floor, speechMs, lastVoice }
  const heard = speechMs >= o.minSpeechMs
  if (now - s.start >= o.maxMs) return { state, verdict: heard ? 'too-long' : 'no-speech' }
  if (heard && lastVoice !== null && now - lastVoice >= o.silenceMs) return { state, verdict: 'speech-end' }
  if (!heard && now - s.start >= o.idleMs) return { state, verdict: 'no-speech' }
  return { state, verdict: null }
}
