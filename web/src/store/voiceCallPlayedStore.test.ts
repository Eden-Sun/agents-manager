import { afterEach, test } from 'node:test'
import assert from 'node:assert/strict'
import type { VoiceCallCallbacks } from '../api/voiceCall'
import { resetVoiceCallForTest, setVoiceCallDepsForTest, startVoiceCall, toggleVoiceCallMute } from './voiceCall'

let clock = { wall: 0, steady: 0 }

afterEach(() => resetVoiceCallForTest())

const loud = () => {
  const buf = new ArrayBuffer(960)
  new DataView(buf).setInt16(0, 3000, true)
  return buf
}

async function call(act: (cb: VoiceCallCallbacks) => void) {
  const got: number[] = []
  clock = { wall: 1_000_000, steady: 500 }
  let cb: VoiceCallCallbacks | null = null
  setVoiceCallDepsForTest({
    support: () => 'ok',
    foreground: () => true,
    now: () => clock.wall,
    monotonic: () => clock.steady,
    startAudio: async () => ({ play: () => ({ inMs: 5, dropped: () => false, started: () => true }), stop() {} }),
    connect: ((_id: string, callbacks: VoiceCallCallbacks) => {
      cb = callbacks
      return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {}, played: (ms: number) => got.push(ms) }
    }) as never,
  })
  await startVoiceCall('b1', 'bot')
  act(cb!)
  await new Promise((r) => setTimeout(r, 100))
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

test('a step of the wall clock between the tap and the sound does not move the figure', async () => {
  assert.deepEqual(await call((cb) => {
    clock.wall -= 3_600_000
    clock.steady += 2000
    cb.onAudio(loud())
  }), [2005])
})
