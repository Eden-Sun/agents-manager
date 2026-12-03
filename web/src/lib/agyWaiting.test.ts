import test from 'node:test'
import assert from 'node:assert/strict'
import type { Run } from '../api/types'
import { AGY_REPORT_STALE_MS, agyWaiting, agyWaitingLabel } from './agyWaiting.ts'

const NOW = Date.parse('2026-12-03T04:00:00.000Z')
const run = (over: Partial<Run>) =>
  ({ ...({} as Run), state: 'running', agent_status: 'idle', agy_waiting: { tasks: 1, reported_at: new Date(NOW - 60_000).toISOString(), on_screen: false }, ...over }) as Run

test('回合進行中、agy 閒置、有背景工作才算在等', () => {
  assert.deepEqual(agyWaiting(run({}), true, NOW), { tasks: 1, staleSince: null, insertable: true })
  assert.equal(agyWaiting(run({}), false, NOW), null, '回合已經結束')
  assert.equal(agyWaiting(run({ agent_status: 'working' }), true, NOW), null)
  assert.equal(agyWaiting(run({ agy_waiting: null }), true, NOW), null)
  assert.equal(agyWaiting(null, true, NOW), null)
})

test('太久沒回報而且終端也沒標著背景工作，才標上次回報的時間', () => {
  const at = NOW - AGY_REPORT_STALE_MS
  const old = { tasks: 1, reported_at: new Date(at).toISOString(), on_screen: false }
  assert.equal(agyWaiting(run({ agy_waiting: old }), true, NOW)?.staleSince, at)
  assert.equal(agyWaiting(run({ agy_waiting: old }), true, NOW)?.insertable, false)
  assert.equal(agyWaiting(run({}), true, NOW, true)?.insertable, false, '前一則還在排隊')
  assert.equal(agyWaiting(run({ agy_waiting: { ...old, on_screen: true } }), true, NOW)?.staleSince, null)
  assert.equal(agyWaiting(run({ agy_waiting: { ...old, reported_at: null } }), true, NOW)?.staleSince, null)
})

test('泡泡文字：沒有排隊就不寫排隊', () => {
  assert.equal(agyWaitingLabel(2, 0), 'agy 閒置・背景工作 2 個')
  assert.equal(agyWaitingLabel(2, 3), 'agy 閒置・背景工作 2 個 · 3 則訊息排隊')
})
