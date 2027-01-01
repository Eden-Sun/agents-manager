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

test('a call with the opening line has no tone and no hint after it', async () => {
  assert.deepEqual(await call((cb) => {
    cb.onState(state('pending'))
    cb.onNotice({ code: 'line_start' })
    cb.onAudio(loud())
    cb.onState(state('sent'))
    cb.onNotice({ code: 'line_end' })
  }), { tones: 0, hint: false })
})

test('a call without the line keeps the hint', async () => {
  assert.deepEqual(await call((cb) => cb.onState(state('sent'))), { tones: 0, hint: true })
})

test('the bot speaking without the line takes the hint away for good', async () => {
  let on!: VoiceCallCallbacks
  assert.deepEqual(await call((cb) => {
    on = cb
    cb.onState(state('sent'))
  }), { tones: 0, hint: true })
  on.onAudio(loud())
  on.onState(state('sent'))
  assert.equal(useVoiceCallStore.getState().greetHint, false)
})

test('played_ms skips the line and reports the first voice after it', async () => {
  const got: number[] = []
  let cb: VoiceCallCallbacks | null = null
  let at = 0
  setVoiceCallDepsForTest({
    support: () => 'ok',
    foreground: () => true,
    monotonic: () => at,
    startAudio: async () => ({ play: () => ({ inMs: 1, dropped: () => false, started: () => true }), stop() {} }),
    connect: ((_id: string, callbacks: VoiceCallCallbacks) => {
      cb = callbacks
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {}, played: (ms: number) => got.push(ms) }
    }) as never,
  })
  await startVoiceCall('b1', 'bot')
  const on = cb as unknown as VoiceCallCallbacks
  at = 100
  on.onNotice({ code: 'line_start' })
  on.onAudio(loud())
  at = 5000
  on.onNotice({ code: 'line_end' })
  on.onAudio(loud())
  await new Promise((r) => setTimeout(r, 120))
  assert.deepEqual(got, [5001])
})
