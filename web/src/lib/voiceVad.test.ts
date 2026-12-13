import test from 'node:test'
import assert from 'node:assert/strict'
import { rmsLevel, vadInit, vadStep, VAD_DEFAULTS, type VadState, type VadVerdict } from './voiceVad'

function feed(levels: number[], stepMs = 100): { verdict: VadVerdict; at: number } {
  let s: VadState = vadInit(0)
  for (let i = 0; i < levels.length; i++) {
    const at = (i + 1) * stepMs
    const out = vadStep(s, levels[i], at)
    s = out.state
    if (out.verdict) return { verdict: out.verdict, at }
  }
  return { verdict: null, at: levels.length * stepMs }
}

const quiet = (n: number) => Array<number>(n).fill(0.002)
const loud = (n: number) => Array<number>(n).fill(0.2)

test('說完一句、靜音超過門檻就判定說完', () => {
  const out = feed([...quiet(5), ...loud(10), ...quiet(20)])
  assert.equal(out.verdict, 'speech-end')
  assert.equal(out.at, 1500 + VAD_DEFAULTS.silenceMs)
})

test('句中短暫停頓不算說完', () => {
  assert.equal(feed([...loud(5), ...quiet(8), ...loud(5), ...quiet(5)]).verdict, null)
})

test('只有一下雜音（短於最短語音）不算說話，久了判定沒聲音', () => {
  const out = feed([...quiet(3), ...loud(1), ...quiet(400)])
  assert.equal(out.verdict, 'no-speech')
  assert.equal(out.at, VAD_DEFAULTS.idleMs)
})

test('背景噪音高時門檻跟著抬高', () => {
  const noisy = Array<number>(400).fill(0.03)
  assert.equal(feed(noisy).verdict, 'no-speech')
})

test('講太久到上限就先停', () => {
  assert.equal(feed(loud(600)).verdict, 'too-long')
})

test('RMS', () => {
  assert.equal(rmsLevel([]), 0)
  assert.ok(Math.abs(rmsLevel([0.5, -0.5]) - 0.5) < 1e-9)
})
