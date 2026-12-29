import type { StartCallAudio, VoiceCallAudio } from './voiceCallAudio'

export const MIC_OPEN_TIMEOUT_MS = 15_000

export class MicSuperseded extends Error {
  constructor() {
    super('mic_superseded')
  }
}

const opened = new Set<VoiceCallAudio>()
let wanted = 0
let seq = 0
let queue: Promise<unknown> = Promise.resolve()

export function acquireCallMic(start: StartCallAudio, args: Parameters<StartCallAudio>[0]): Promise<VoiceCallAudio> {
  const token = ++seq
  wanted = token
  const run = queue.then(
    () =>
      new Promise<VoiceCallAudio>((resolve, reject) => {
        if (wanted !== token) {
          reject(new MicSuperseded())
          return
        }
        let finished = false
        const timer = setTimeout(() => {
          finished = true
          reject(new Error('mic_timeout'))
        }, MIC_OPEN_TIMEOUT_MS)
        start(args).then(
          (audio) => {
            clearTimeout(timer)
            if (finished) {
              audio.stop()
              return
            }
            finished = true
            if (wanted !== token) {
              audio.stop()
              reject(new MicSuperseded())
              return
            }
            opened.add(audio)
            resolve(audio)
          },
          (e: unknown) => {
            clearTimeout(timer)
            if (finished) return
            finished = true
            reject(e)
          },
        )
      }),
  )
  queue = run.catch(() => undefined)
  return run
}

export function releaseCallMic(): void {
  wanted = 0
  for (const audio of [...opened]) {
    opened.delete(audio)
    audio.stop()
  }
}

export function openCallMicCount(): number {
  return opened.size
}

export function resetCallMicForTest(): void {
  wanted = 0
  opened.clear()
  queue = Promise.resolve()
}
