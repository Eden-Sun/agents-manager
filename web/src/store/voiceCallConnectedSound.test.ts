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
  ['the daemon greets, so there is no tone', ['connecting', 'listening/pending', 'listening/sent'], 0],
  ['the greeting is skipped, so the tone plays', ['connecting', 'listening/pending', 'listening/skipped'], 1],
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
            else {
              const [name, greeting] = state.split('/') as [VoiceCallServerState, 'pending' | 'sent' | 'skipped' | undefined]
              cb.onState({ call_id: 'c1', state: name, muted: false, attention: false, greeting })
            }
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
