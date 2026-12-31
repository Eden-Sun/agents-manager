import type { VoiceCallStateMsg } from '../api/voiceCall'

export const VOICE_CALL_GREET_WAIT_MS = 3_000
const BOT_SOUND_PEAK = 200

export function audible(frame: ArrayBuffer): boolean {
  const view = new DataView(frame)
  for (let i = 0; i + 1 < view.byteLength; i += 2) {
    if (Math.abs(view.getInt16(i, true)) >= BOT_SOUND_PEAK) return true
  }
  return false
}

export function createCallGreeting(playTone: () => void, showHint: (on: boolean) => void, waitMs = VOICE_CALL_GREET_WAIT_MS) {
  let greeting: VoiceCallStateMsg['greeting']
  let toneOwed = false
  let botSpoke = false
  let lined = false
  let overdue = false
  let timer: ReturnType<typeof setTimeout> | null = null

  const stopWaiting = () => {
    if (timer) clearTimeout(timer)
    timer = null
  }
  const heard = () => {
    botSpoke = true
    toneOwed = false
    stopWaiting()
    showHint(false)
  }
  const settleHint = () => {
    if (overdue && greeting === 'sent' && !botSpoke && !lined) showHint(true)
  }
  const settleTone = (state: VoiceCallStateMsg['state']) => {
    if (!toneOwed || greeting === 'pending') return
    toneOwed = false
    if (greeting !== 'sent' && state === 'listening') playTone()
  }

  return {
    established(msg: VoiceCallStateMsg) {
      greeting = msg.greeting
      botSpoke ||= msg.state === 'speaking'
      toneOwed = msg.state === 'listening' && !botSpoke
      overdue = false
      if (!botSpoke && (greeting === 'pending' || greeting === 'sent')) {
        timer = setTimeout(() => {
          timer = null
          overdue = true
          settleHint()
        }, waitMs + (msg.greeting_ms ?? 0))
      }
      settleTone(msg.state)
    },
    state(msg: VoiceCallStateMsg) {
      greeting = msg.greeting
      settleTone(msg.state)
      if (msg.state === 'speaking') heard()
      settleHint()
    },
    line() {
      lined = true
      showHint(false)
    },
    audio(frame: ArrayBuffer) {
      if (!botSpoke && audible(frame)) heard()
    },
    reset() {
      stopWaiting()
      greeting = undefined
      toneOwed = false
      botSpoke = false
      lined = false
      overdue = false
      showHint(false)
    },
  }
}
