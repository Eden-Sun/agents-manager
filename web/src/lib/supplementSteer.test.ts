import test from 'node:test'
import assert from 'node:assert/strict'
import { canSteerSupplement, phoneSteerVisible, supplementSendsNow } from './supplementSteer.ts'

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

test('補充只有在能插進回合且帶附件時走 send-now；純文字維持原本的併排輸入', () => {
  assert.equal(supplementSendsNow(true, 1), true)
  assert.equal(supplementSendsNow(true, 0), false)
  assert.equal(supplementSendsNow(false, 1), false)
  assert.equal(supplementSendsNow(false, 0), false)
})

test('手機補充按鈕：回合執行中、有字或有附件才出現；claude 與可插入的 codex 都出現', () => {
  assert.equal(phoneSteerVisible(true, true, false, true, true), true)
  assert.equal(phoneSteerVisible(true, false, true, true, true), true)
  assert.equal(phoneSteerVisible(true, false, true, true, false), true, '非 steerable 的 claude 仍顯示，附件由按鈕本身停用')
  assert.equal(phoneSteerVisible(true, true, false, false, true), true, '可插入的 codex 顯示')
  assert.equal(phoneSteerVisible(true, true, false, false, false), false, '不可插入的 codex 不顯示')
  assert.equal(phoneSteerVisible(true, false, false, true, true), false, '沒有字也沒有附件不顯示')
  assert.equal(phoneSteerVisible(false, true, true, true, true), false, '回合沒在執行不顯示')
})
