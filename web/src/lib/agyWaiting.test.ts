import test from 'node:test'
import assert from 'node:assert/strict'
import type { Run } from '../api/types'
import { agyWaiting, agyWaitingLabel } from './agyWaiting.ts'

const NOW = Date.parse('2026-12-03T04:00:00.000Z')
const run = (over: Partial<Run>) =>
  ({ ...({} as Run), state: 'running', agent_status: 'idle', agy_waiting: { tasks: 1, reported_at: new Date(NOW - 60_000).toISOString() }, ...over }) as Run

test('回合進行中、agy 閒置、有背景工作才算在等', () => {
  assert.deepEqual(agyWaiting(run({}), true, NOW), { tasks: 1, reportedAt: null, insertable: true, held: null })
  assert.equal(agyWaiting(run({}), false, NOW), null, '回合已經結束')
  assert.equal(agyWaiting(run({ agent_status: 'working' }), true, NOW), null)
  assert.equal(agyWaiting(run({ agy_waiting: null }), true, NOW), null)
  assert.equal(agyWaiting(null, true, NOW), null)
})

test('等再久都能直接補充；時間只用來標上次回報', () => {
  const at = NOW - 30 * 60_000
  const old = { tasks: 1, reported_at: new Date(at).toISOString() }
  assert.deepEqual(agyWaiting(run({ agy_waiting: old }), true, NOW), { tasks: 1, reportedAt: at, insertable: true, held: null })
  assert.equal(agyWaiting(run({ agy_waiting: { ...old, reported_at: null } }), true, NOW)?.reportedAt, null)
})

test('自己的訊息還在排隊時說明為什麼沒插進去', () => {
  const held = run({ agy_waiting: { tasks: 1, reported_at: null, held: 'terminal_input' } })
  assert.equal(agyWaiting(held, true, NOW, true)?.held, '訊息先排隊：終端裡有草稿或選單要先處理')
  assert.equal(agyWaiting(held, true, NOW, true)?.insertable, false)
  assert.equal(agyWaiting(held, true, NOW)?.held, null, '沒有排隊的訊息就不說')
  assert.equal(agyWaiting(run({ agy_waiting: { tasks: 1, reported_at: null, held: 'checking' } }), true, NOW, true)?.held, null)
})

test('泡泡文字：沒有排隊就不寫排隊', () => {
  assert.equal(agyWaitingLabel(2, 0), 'agy 閒置・背景工作 2 個')
  assert.equal(agyWaitingLabel(2, 3), 'agy 閒置・背景工作 2 個 · 3 則訊息排隊')
})
