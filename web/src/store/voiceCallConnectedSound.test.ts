import test, { afterEach, before, after } from 'node:test'
import assert from 'node:assert/strict'
import { setupDom, teardownDom } from '../testing/domHarness'
import type { VoiceCallServerState } from '../api/voiceCall'
import { playConnectedSound } from '../lib/voiceCallAudio'

before(setupDom)
after(teardownDom)
afterEach(async () => (await import('./voiceCall')).resetVoiceCallForTest())

for (const [name, states, want] of [
  ['接通後第一次聆聽中響一次', ['switching', 'connecting', 'listening'], 1],
  ['之後每輪回到聆聽中不再響', ['connecting', 'listening', 'thinking', 'speaking', 'listening'], 1],
  ['保留中掉線後不再響', ['connecting', 'listening', 'detach'], 1],
  ['還沒接通不響', ['switching', 'connecting', 'unknown'], 0],
  ['Claude 先開口就不用提示音', ['connecting', 'speaking', 'listening'], 0],
] as const) {
  test(name, async () => {
    const { setVoiceCallDepsForTest, startVoiceCall } = await import('./voiceCall')
    let rang = 0
    setVoiceCallDepsForTest({
      support: () => 'ok',
      foreground: () => true,
      holdStatus: async () => 'gone',
      startAudio: async () => ({ play() {}, stop() {}, connected() { rang++ } }),
      connect: (_id, cb, _deps, ready) => {
        void ready?.then(() => {
          for (const state of states) {
            if (state === 'detach') cb.onDetached()
            else cb.onState({ call_id: 'c1', state: state as VoiceCallServerState, muted: false, attention: false })
          }
        })
        return { sendAudio() {}, setMuted() {}, hangup() {}, hold() {}, close() {} }
      },
    })
    await startVoiceCall('b1', 'bot')
    await new Promise((r) => setTimeout(r, 0))
    assert.equal(rang, want)
  })
}

test('提示音是兩聲上揚的短音，接到喇叭並自己結束', () => {
  const out = {}
  const notes: { hz: number; start: number; stop: number }[] = []
  const reached: unknown[] = []
  const ctx = {
    currentTime: 5,
    destination: out,
    createGain: () => ({
      gain: { setValueAtTime() {}, exponentialRampToValueAtTime() {} },
      connect: (to: unknown) => reached.push(to),
      disconnect() {},
    }),
    createOscillator: () => {
      const note = { hz: 0, start: 0, stop: 0 }
      notes.push(note)
      return {
        frequency: { set value(v: number) { note.hz = v } },
        connect() {},
        start: (at: number) => { note.start = at },
        stop: (at: number) => { note.stop = at },
      }
    },
  }
  playConnectedSound(ctx as unknown as AudioContext)
  assert.equal(notes.length, 2)
  assert.deepEqual(reached, [out, out])
  assert.ok(notes[1].hz > notes[0].hz && notes[1].start > notes[0].start)
  assert.ok(notes.every((n) => n.start >= 5 && n.stop > n.start && n.stop < 5.5))
})
