import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import type { VoiceCallCallbacks, VoiceCallStateMsg } from '../api/voiceCall'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, startVoiceCall, useVoiceCallStore } from './voiceCall'

afterEach(() => resetVoiceCallForTest())

const loud = () => {
  const buf = new ArrayBuffer(960)
  new DataView(buf).setInt16(0, 3000, true)
  return buf
}
const state = (greeting: VoiceCallStateMsg['greeting']): VoiceCallStateMsg => ({ call_id: 'c1', state: 'listening', muted: false, attention: false, greeting, greeting_ms: 1 })

async function call(act: (cb: VoiceCallCallbacks) => void) {
  let cb: VoiceCallCallbacks | null = null
  let tones = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    foreground: () => true,
    startAudio: async () => ({ play() {}, connected: () => void tones++, stop() {} }),
    connect: ((_id: string, callbacks: VoiceCallCallbacks) => {
      cb = callbacks
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
    }) as never,
  })
  await startVoiceCall('b1', 'bot')
  act(cb!)
  await new Promise((r) => setTimeout(r, 3100))
  return { tones, hint: useVoiceCallStore.getState().greetHint }
}

test('the opening line is not the bot speaking: no tone, and the hint still comes', async () => {
  assert.deepEqual(await call((cb) => {
    cb.onState(state('pending'))
    cb.onNotice({ code: 'line_start' })
    cb.onAudio(loud())
    cb.onState(state('sent'))
    cb.onNotice({ code: 'line_end' })
  }), { tones: 0, hint: true })
})

test('the bot speaking after the line keeps the hint away', async () => {
  assert.deepEqual(await call((cb) => {
    cb.onState(state('sent'))
    cb.onNotice({ code: 'line_start' })
    cb.onAudio(loud())
    cb.onNotice({ code: 'line_end' })
    cb.onAudio(loud())
  }), { tones: 0, hint: false })
})
