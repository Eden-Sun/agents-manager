import test from 'node:test'
import assert from 'node:assert/strict'
import type { Bot } from '../api/types'
import { autoLowPriority, fiveHourHit, lowPriorityView } from './lowPriority'

const base = { kind: 'claude', role: 'executor', limit_hit: null, low_priority: null } as unknown as Bot
const hit = (bucket: string | null) => ({ message: 'You hit your limit', until: '2026-12-05T12:00:00Z', bucket })

test('lowPriorityView：只有 claude 的 5 小時撞限給「以低優先權繼續」，7 天撞限不給', () => {
  assert.deepEqual(lowPriorityView({ ...base, limit_hit: hit('five_hour') }), { kind: 'offer' })
  assert.deepEqual(lowPriorityView({ ...base, limit_hit: hit('seven_day') }), { kind: 'hidden' })
  assert.deepEqual(lowPriorityView({ ...base, limit_hit: hit(null) }), { kind: 'hidden' }, '不知道桶就不給')
  assert.deepEqual(lowPriorityView({ ...base }), { kind: 'hidden' })
  assert.deepEqual(lowPriorityView({ ...base, kind: 'codex', limit_hit: hit('five_hour') }), { kind: 'hidden' })
  assert.equal(fiveHourHit({ limit_hit: hit('five_hour') }), true)
})

test('lowPriorityView：低優先權中顯示停止，等待算力與到期時間帶出來；本週用完只說明', () => {
  const active = { active: true, until: '2026-12-05T12:00:00Z', waiting: false, exhausted: false }
  assert.deepEqual(lowPriorityView({ ...base, limit_hit: hit('five_hour'), low_priority: active }), { kind: 'active', until: '2026-12-05T12:00:00Z', waiting: false })
  assert.deepEqual(lowPriorityView({ ...base, low_priority: { ...active, waiting: true } }), { kind: 'active', until: '2026-12-05T12:00:00Z', waiting: true })
  assert.deepEqual(lowPriorityView({ ...base, limit_hit: hit('five_hour'), low_priority: { ...active, exhausted: true, active: false } }), { kind: 'exhausted' })
})

test('autoLowPriority：設定有寫就以設定為準，沒寫照角色（執行者開，其他關）', () => {
  assert.equal(autoLowPriority({ role: 'executor' } as Bot), true)
  assert.equal(autoLowPriority({ role: 'manager' } as Bot), false)
  assert.equal(autoLowPriority({ role: null } as unknown as Bot), false)
  assert.equal(autoLowPriority({ role: 'manager', auto_low_priority: true } as Bot), true)
  assert.equal(autoLowPriority({ role: 'executor', auto_low_priority: false } as Bot), false)
})
