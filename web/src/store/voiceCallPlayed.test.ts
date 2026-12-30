import test from 'node:test'
import assert from 'node:assert/strict'
import { createPlayedReport } from './voiceCallPlayed'

const frame = (level: number) => {
  const buf = new ArrayBuffer(960)
  new DataView(buf).setInt16(0, level, true)
  return buf
}
const at = (inMs: number, dropped = () => false, started = () => true) => ({ inMs, dropped, started })
const wait = () => new Promise((r) => setTimeout(r, 100))

async function run(steps: (p: ReturnType<typeof createPlayedReport>, clock: { now: number }) => void) {
  const clock = { now: 1000 }
  const got: number[] = []
  const p = createPlayedReport(() => clock.now, (ms) => got.push(ms))
  p.begin(1000)
  steps(p, clock)
  await wait()
  p.forget()
  return got
}

test('the first audible frame is reported once, with the wait until it is heard', async () => {
  assert.deepEqual(await run((p, clock) => {
    p.frame(frame(100), at(1), true)
    clock.now = 3000
    p.frame(frame(3000), at(5), true)
    p.frame(frame(3000), at(9), true)
  }), [2005])
})

test('a buffer dropped before it starts gives way to the next audible one', async () => {
  assert.deepEqual(await run((p, clock) => {
    let dropped = false
    p.frame(frame(3000), at(5, () => dropped), true)
    dropped = true
    clock.now = 1100
    p.frame(frame(3000), at(5), true)
  }), [105])
  assert.deepEqual(await run((p) => p.frame(frame(3000), at(5, () => true), true)), [])
})

test('nothing is guessed: no running player, a page in the background, or a call that was left', async () => {
  assert.deepEqual(await run((p) => { p.frame(frame(3000), undefined, true); p.frame(frame(3000), at(1), true) }), [])
  assert.deepEqual(await run((p) => { p.frame(frame(3000), at(1), false); p.frame(frame(3000), at(1), true) }), [])
  assert.deepEqual(await run((p) => { p.frame(frame(3000), at(5), true); p.forget() }), [])
  assert.deepEqual(await run((p) => { p.forget(); p.frame(frame(3000), at(1), true) }), [])
})

test('nothing is sent when the player has not reached the buffer by then', async () => {
  let running = true
  assert.deepEqual(await run((p) => {
    p.frame(frame(3000), at(5, () => false, () => running), true)
    running = false
  }), [])
})
