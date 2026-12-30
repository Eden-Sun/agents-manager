import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import type { VoiceCallCallbacks } from '../api/voiceCall'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, startVoiceCall, toggleVoiceCallMute } from './voiceCall'

afterEach(() => resetVoiceCallForTest())

const loud = () => {
  const buf = new ArrayBuffer(960)
  new DataView(buf).setInt16(0, 3000, true)
  return buf
}

async function call(act: (cb: VoiceCallCallbacks) => void) {
  const got: number[] = []
  let cb: VoiceCallCallbacks | null = null
  setVoiceCallDepsForTest({
    support: () => 'ok',
    foreground: () => true,
    startAudio: async () => ({ play: () => ({ inMs: 5, dropped: () => false }), stop() {} }),
    connect: ((_id: string, callbacks: VoiceCallCallbacks) => {
      cb = callbacks
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {}, played: (ms: number) => got.push(ms) }
    }) as never,
  })
  await startVoiceCall('b1', 'bot')
  act(cb!)
  await new Promise((r) => setTimeout(r, 30))
  return got
}

test('the started call reports the first voice it plays', async () => {
  const got = await call((cb) => cb.onAudio(loud()))
  assert.equal(got.length, 1)
  assert.ok(got[0]! >= 5)
})

test('a muted phone or a call left before the sound starts reports nothing', async () => {
  assert.deepEqual(await call((cb) => { toggleVoiceCallMute(); cb.onAudio(loud()) }), [])
  resetVoiceCallForTest()
  assert.deepEqual(await call((cb) => { cb.onAudio(loud()); toggleVoiceCallMute() }), [])
  resetVoiceCallForTest()
  assert.deepEqual(await call((cb) => { cb.onAudio(loud()); cb.onEnded({ reason: 'hangup' }) }), [])
})
