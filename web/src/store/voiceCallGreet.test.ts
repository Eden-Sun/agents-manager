import test from 'node:test'
import assert from 'node:assert/strict'
import type { VoiceCallStateMsg } from '../api/voiceCall'
import { createCallGreeting } from './voiceCallGreet'

const msg = (state: VoiceCallStateMsg['state'], greeting?: VoiceCallStateMsg['greeting']): VoiceCallStateMsg => ({ call_id: 'c1', state, muted: false, attention: false, greeting })

const frame = (level: number) => {
  const buf = new ArrayBuffer(960)
  new DataView(buf).setInt16(0, level, true)
  return buf
}

const WAIT = 20
const wait = () => new Promise((r) => setTimeout(r, WAIT * 3))

async function run(steps: (g: ReturnType<typeof createCallGreeting>) => void | Promise<void>) {
  let tones = 0
  let hint = false
  const g = createCallGreeting(() => tones++, (on) => (hint = on), WAIT)
  await steps(g)
  await wait()
  const got = { tones, hint }
  g.reset()
  return got
}

test('no greeting: the tone plays at once and there is no hint', async () => {
  assert.deepEqual(await run((g) => { g.established(msg('listening'));  }), { tones: 1, hint: false })
})

test('greeting sent: no tone, and the hint shows after three silent seconds', async () => {
  assert.deepEqual(await run((g) => {
    g.established(msg('listening', 'pending'))
    g.state(msg('listening', 'sent'))
    g.audio(frame(5))
  }), { tones: 0, hint: true })
})

test('the bot speaking in time, by sound or by state, keeps the hint away', async () => {
  for (const speak of [(g: ReturnType<typeof createCallGreeting>) => g.audio(frame(3000)), (g: ReturnType<typeof createCallGreeting>) => g.state(msg('speaking', 'sent'))]) {
    assert.deepEqual(await run((g) => { g.established(msg('listening', 'pending')); g.state(msg('listening', 'sent')); speak(g);  }), { tones: 0, hint: false })
  }
})

test('greeting skipped: the tone plays once, unless the bot is already talking', async () => {
  assert.deepEqual(await run((g) => {
    g.established(msg('listening', 'pending'))
    g.state(msg('listening', 'skipped'))
    g.state(msg('listening', 'skipped'))
  }), { tones: 1, hint: false })
  assert.equal((await run((g) => { g.established(msg('listening', 'pending')); g.state(msg('speaking', 'skipped')); g.state(msg('listening', 'skipped')) })).tones, 0)
})

test('a dropped call owes neither tone nor hint', async () => {
  assert.deepEqual(await run((g) => { g.established(msg('listening', 'pending')); g.reset(); g.state(msg('listening', 'skipped'));  }), { tones: 0, hint: false })
})

test('a greeting decided after the three seconds still gets the hint', async () => {
  assert.deepEqual(await run(async (g) => {
    g.established(msg('listening', 'pending'))
    await wait()
    g.state(msg('listening', 'sent'))
  }), { tones: 0, hint: true })
})

test('no tone once the bot has been heard, whatever is decided later', async () => {
  const got = await run((g) => {
    g.established(msg('listening', 'pending'))
    g.audio(frame(3000))
    g.state(msg('listening', 'skipped'))
  })
  assert.equal(got.tones, 0)
})

test('audio that beats the first state still silences the tone and the hint', async () => {
  for (const first of [msg('listening'), msg('listening', 'skipped'), msg('listening', 'sent'), msg('listening', 'pending'), msg('speaking', 'skipped')]) {
    assert.deepEqual(await run((g) => {
      g.audio(frame(3000))
      g.established(first)
      g.state(msg('listening', first.greeting === 'pending' ? 'skipped' : first.greeting))
    }), { tones: 0, hint: false })
  }
})

test('after a reset the next call is heard afresh', async () => {
  assert.equal((await run((g) => { g.audio(frame(3000)); g.reset(); g.established(msg('listening')) })).tones, 1)
})

test('the hint waits for the cue length on top of the wait', async () => {
  for (const [greeting_ms, hint] of [[0, true], [20, true], [5000, false]] as const) {
    const got = await run((g) => { g.established({ ...msg('listening', 'sent'), greeting_ms }) })
    assert.equal(got.hint, hint, String(greeting_ms))
  }
})
