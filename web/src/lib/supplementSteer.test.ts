import test from 'node:test'
import assert from 'node:assert/strict'
import { canSteerSupplement } from './supplementSteer.ts'

test('補充能插進正在跑的回合：claude ≥ 2.1.281，或 codex 且 send_now 已支援', () => {
  assert.equal(canSteerSupplement('claude', true, '2.1.281'), true)
  assert.equal(canSteerSupplement('claude', true, '2.2.0'), true)
  assert.equal(canSteerSupplement('claude', true, '2.1.280'), false)
  assert.equal(canSteerSupplement('claude', true, null), false)
  assert.equal(canSteerSupplement('claude', false, '2.1.300'), false)
  assert.equal(canSteerSupplement('codex', true, null), true)
  assert.equal(canSteerSupplement('codex', false, null), false)
  assert.equal(canSteerSupplement('agy', true, null), false)
  assert.equal(canSteerSupplement(undefined, true, '2.1.300'), false)
})
