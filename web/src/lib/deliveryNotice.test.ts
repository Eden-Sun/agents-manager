import test from 'node:test'
import assert from 'node:assert/strict'
import type { Turn } from '../api/types.ts'
import { toTurn } from '../api/normalize.ts'
import { deliveryNotice } from './deliveryNotice.ts'

const turn = (p: Partial<Turn>) => ({ delivery: 'ok', unverified: false, autoResend: true, ...p }) as Turn

test('有證據就不標', () => {
  assert.equal(deliveryNotice(turn({ unverified: false })), 'none')
})

test('沒有證據但會自動重送：只放 hover，不給使用者層級警示', () => {
  assert.equal(deliveryNotice(turn({ unverified: true, autoResend: true })), 'hint')
})

test('沒有證據又不會重送：這種才標「未驗證送達」', () => {
  assert.equal(deliveryNotice(turn({ unverified: true, autoResend: false })), 'warn')
})

test('unknown／failed 由 delivery 自己顯示，不走這條；沒有 turn 也不標', () => {
  assert.equal(deliveryNotice(turn({ delivery: 'unknown', unverified: true, autoResend: false })), 'none')
  assert.equal(deliveryNotice(turn({ delivery: 'failed', unverified: true, autoResend: false })), 'none')
  assert.equal(deliveryNotice(undefined), 'none')
})

const wire = (p: Record<string, unknown>) =>
  toTurn({ id: 't1', conversation_id: 'c1', origin: 'web', status: 'in_flight', delivery: 'ok', delivery_verified: 0, auto_resend: 0, resend_count: 1, ...p })

test('補送過一次、hook 回報並完成後 daemon 寫成已驗證：不再標', () => {
  assert.equal(deliveryNotice(wire({ status: 'completed', delivery_verified: 1, native_turn_id: 'n1' })), 'none')
})

test('還沒完成、或備援收尾沒有 hook 證據的：照舊標「未驗證送達」', () => {
  assert.equal(deliveryNotice(wire({ status: 'in_flight' })), 'warn')
  assert.equal(deliveryNotice(wire({ status: 'completed_fallback' })), 'warn')
})

test('回合進行中、bot 對這一回合有輸出或活動：不標；沒有跡象、別的回合的進度、或已結束仍未驗證：照標', () => {
  const live = (p: Partial<{ turnId: string; text: string; activity: string }>) => ({ turnId: 't1', text: '', activity: '', ...p })
  const flying = wire({ status: 'in_flight' })
  for (const [name, turn, work, want] of [
    ['有活動列', flying, live({ activity: '26s ↓1.4k tokens' }), 'none'],
    ['有輸出文字', flying, live({ text: '好的' }), 'none'],
    ['進度是空的', flying, live({ activity: '  ' }), 'warn'],
    ['沒有進度', flying, null, 'warn'],
    ['別的回合的進度', flying, live({ turnId: 't0', text: '上一則' }), 'warn'],
    ['備援收尾後殘留的進度', wire({ status: 'completed_fallback' }), live({ text: '好的' }), 'warn'],
    ['會自動重送的仍是 hint', wire({ status: 'in_flight', auto_resend: 1 }), live({ text: '好的' }), 'hint'],
    ['已驗證', wire({ status: 'in_flight', delivery_verified: 1 }), live({ text: '好的' }), 'none'],
  ] as const) {
    assert.equal(deliveryNotice(turn, work), want, name)
  }
})
