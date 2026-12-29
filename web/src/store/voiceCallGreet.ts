import type { VoiceCallStateMsg } from '../api/voiceCall'

export const VOICE_CALL_GREET_WAIT_MS = 3_000
const BOT_SOUND_PEAK = 200

function audible(frame: ArrayBuffer): boolean {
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
  let timer: ReturnType<typeof setTimeout> | null = null

  const stopWaiting = () => {
    if (timer) clearTimeout(timer)
    timer = null
  }
  const heard = () => {
    botSpoke = true
    stopWaiting()
    showHint(false)
  }
  const settleTone = (state: VoiceCallStateMsg['state']) => {
    if (!toneOwed || greeting === 'pending') return
    toneOwed = false
    if (greeting !== 'sent' && state === 'listening') playTone()
  }

  return {
    established(msg: VoiceCallStateMsg) {
      greeting = msg.greeting
      toneOwed = msg.state === 'listening'
      botSpoke = msg.state === 'speaking'
      if (!botSpoke && (greeting === 'pending' || greeting === 'sent')) {
        timer = setTimeout(() => {
          timer = null
          if (greeting === 'sent' && !botSpoke) showHint(true)
        }, waitMs)
      }
      settleTone(msg.state)
    },
    state(msg: VoiceCallStateMsg) {
      greeting = msg.greeting
      settleTone(msg.state)
      if (msg.state === 'speaking') heard()
    },
    audio(frame: ArrayBuffer) {
      if (!botSpoke && audible(frame)) heard()
    },
    reset() {
      stopWaiting()
      greeting = undefined
      toneOwed = false
      botSpoke = false
      showHint(false)
    },
  }
}
