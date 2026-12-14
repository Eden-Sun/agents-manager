import { test } from 'node:test'
import assert from 'node:assert/strict'
import { float32ToPcm16, LIVE_PCM_MIME, LIVE_PCM_SAMPLE_RATE } from './voiceRecorder'

test('float32ToPcm16 converts samples at the native rate', () => {
  const out = float32ToPcm16(new Float32Array([0, 0.5, -0.5, 1, -1, 2]), LIVE_PCM_SAMPLE_RATE)
  assert.deepEqual([...out], [0, 16383, -16384, 32767, -32768, 32767])
})

test('float32ToPcm16 resamples to 16kHz', () => {
  const input = new Float32Array(4800).fill(0.25)
  const out = float32ToPcm16(input, 48000)
  assert.equal(out.length, 1600)
  assert.equal(out[0], 8191)
  assert.equal(LIVE_PCM_MIME, 'audio/pcm;rate=16000')
})
