import test from 'node:test'
import assert from 'node:assert/strict'
import type { Message, Turn } from '../api/types'
import { noteQueuedTurn, startingSend, startingSendLabel } from './startingSend.ts'

const turn = (p: Partial<Turn>) =>
  ({ id: 't1', status: 'queued', delivery: 'pending', awaitsStart: true, startError: null, ...p }) as Turn
const msg = (p: Partial<Message>) =>
  ({ id: 'm1', turn_id: 't1', role: 'user', content: '幫我跑測試', attachments: [], ...p }) as Message

test('a queued turn the daemon took for a stopped bot is the one waiting for the start', () => {
  const s = startingSend({ t1: turn({}) }, [msg({}), msg({ id: 'm2', role: 'system', content: '別的' })])
  assert.deepEqual(s, { turnId: 't1', text: '幫我跑測試', attachments: 0, startError: null })
  assert.equal(startingSendLabel(s!), '啟動中，起來後自動送出：')
  const failed = startingSend({ t1: turn({ startError: '找不到 claude' }) }, [msg({})])
  assert.equal(startingSendLabel(failed!), '沒能啟動（找不到 claude），還沒送出：')
  assert.equal(startingSendLabel(failed!, true), '啟動中，起來後自動送出：', '按了重新啟動、run 起來了：舊原因不算數')
})

test('relay lane 的 awaits_start 不是使用者的啟動中寄送', () => {
  assert.equal(startingSend({ t1: turn({ queue_class: 'relay' }) }, [msg({})]), null)
  assert.equal(startingSend({ t1: turn({ queue_class: 'daemon' }) }, [msg({})]), null)
  assert.equal(startingSend({ t1: turn({ queue_class: 'user' }) }, [msg({})])?.turnId, 't1')
})

test('AGM queued dispatches and already-sent turns are not a starting send', () => {
  assert.equal(startingSend({ t1: turn({ awaitsStart: false }) }, [msg({})]), null, 'AGM 派工排的')
  assert.equal(startingSend({ t1: turn({ status: 'in_flight' }) }, [msg({})]), null, '已經送出去了')
  assert.equal(startingSend(undefined, undefined), null)
})

test('the HTTP answer seeds the queued turn unless its frame already landed', () => {
  const s = noteQueuedTurn({ turns: {} }, 'b1', 't1', 'crid-1', true)
  assert.ok('turns' in s)
  const t = (s as { turns: Record<string, Record<string, Turn>> }).turns.b1.t1
  assert.equal(t.status, 'queued')
  assert.equal(t.awaitsStart, true)
  const later = { turns: { b1: { t1: turn({ startError: 'x' }) } } }
  assert.deepEqual(noteQueuedTurn(later, 'b1', 't1', 'crid-1', true), {}, 'frame 先到的比較新，不蓋')
})

test('the daemon turn JSON carries awaits_start and start_error through to the store', async () => {
  const { toTurn } = await import('../api/normalize.ts')
  const t = toTurn({ id: 't1', status: 'queued', delivery: 'pending', awaits_start: 1, start_error: '找不到 claude' }, 'b1')!
  assert.equal(t.awaitsStart, true)
  assert.equal(t.startError, '找不到 claude')
  const old = toTurn({ id: 't2', status: 'queued', delivery: 'pending' }, 'b1')!
  assert.equal(old.awaitsStart, false, '舊 daemon 沒有這一欄：當作 AGM 的排隊')
  assert.equal(old.startError, null)
})

test('兩則都在等 bot 起來：拿最早排的那一則，不是 map 插入順序的第一則（daemon 回的 turns 是 created_at 倒序）', () => {
  const newer = turn({ id: 't2', created_at: '2026-10-13T10:00:02.000Z' })
  const older = turn({ id: 't1', created_at: '2026-10-13T10:00:01.000Z' })
  const s = startingSend({ t2: newer, t1: older }, [
    msg({ id: 'm2', turn_id: 't2', content: '第二則' }),
    msg({ id: 'm1', turn_id: 't1', content: '第一則' }),
  ])
  assert.equal(s?.turnId, 't1', 'daemon 先起來的是最早排的那一則；撤回也要撤這一則')
  assert.equal(s?.text, '第一則')
})
