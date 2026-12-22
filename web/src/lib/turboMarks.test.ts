import test from 'node:test'
import assert from 'node:assert/strict'
import { turboAccountBots, turboGlobalMark, turboSyncKey } from './turboMarks.ts'

test('turboGlobalMark：開著顯示顆數，關了還有等待的顯示換回中，其餘不顯示', () => {
  assert.equal(turboGlobalMark(null), null)
  assert.deepEqual(turboGlobalMark({ enabled: true, counts: { switched: 3, waiting: 1, excluded: 2 } }), { kind: 'on', switched: 3, waiting: 1 })
  assert.deepEqual(turboGlobalMark({ enabled: true, counts: null }), { kind: 'on', switched: 0, waiting: 0 })
  assert.deepEqual(turboGlobalMark({ enabled: false, counts: { switched: 0, waiting: 2, excluded: 0 } }), { kind: 'returning', waiting: 2 })
  assert.equal(turboGlobalMark({ enabled: false, counts: { switched: 0, waiting: 0, excluded: 5 } }), null)
  assert.equal(turboGlobalMark({ enabled: false, counts: null }), null)
})

test('turboSyncKey：任何一顆 bot 的 turbo 或執行狀態變了就換值', () => {
  const bots = [{ id: 'a', turbo: null }, { id: 'b', turbo: 'waiting' as const }]
  const idle = turboSyncKey(bots, () => false)
  assert.equal(idle, turboSyncKey(bots, () => false))
  assert.notEqual(idle, turboSyncKey(bots, (id) => id === 'a'))
  assert.notEqual(idle, turboSyncKey([{ id: 'a', turbo: null }, { id: 'b', turbo: 'switched' as const }], () => false))
})

test('turboAccountBots：只算同帳號、已切換或等待中的 claude bot', () => {
  const bots = [
    { kind: 'claude' as const, turbo: 'switched' as const, identity: 'cc1' },
    { kind: 'claude' as const, turbo: 'waiting' as const, identity: 'cc1' },
    { kind: 'claude' as const, turbo: 'excluded' as const, identity: 'cc1' },
    { kind: 'claude' as const, turbo: 'switched' as const, identity: 'cc2' },
    { kind: 'codex' as const, turbo: null, identity: 'cc1' },
  ]
  assert.equal(turboAccountBots(bots, (b) => b.identity === 'cc1'), 2)
  assert.equal(turboAccountBots(bots, (b) => b.identity === 'cc3'), 0)
})
