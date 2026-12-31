import type { VoiceScheduled } from '../lib/voiceCallAudio'
import { audible } from './voiceCallGreet'

export const PLAYED_CHECK_AFTER_MS = 50

export function createPlayedReport(now: () => number, report: (ms: number) => void) {
  let pressedAt: number | null = null
  let found: VoiceScheduled | null = null
  let timer: ReturnType<typeof setTimeout> | null = null

  const forget = () => {
    if (timer) clearTimeout(timer)
    timer = null
    pressedAt = null
    found = null
  }

  return {
    forget,
    begin(at: number) {
      forget()
      pressedAt = at
    },
    frame(frame: ArrayBuffer, scheduled: VoiceScheduled | void, foreground: boolean) {
      if (pressedAt === null || (found && !found.dropped()) || !audible(frame)) return
      if (!scheduled || !foreground) {
        forget()
        return
      }
      found = scheduled
      const ms = Math.round(now() - pressedAt + scheduled.inMs)
      if (timer) clearTimeout(timer)
      timer = setTimeout(() => {
        timer = null
        if (scheduled.dropped()) return
        forget()
        if (scheduled.started()) report(ms)
      }, scheduled.inMs + PLAYED_CHECK_AFTER_MS)
    },
  }
}
