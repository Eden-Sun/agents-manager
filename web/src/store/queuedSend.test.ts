import test from 'node:test'
import assert from 'node:assert/strict'
import { queuedNoticesFor, queuedSendFor, queuedSendsFor } from './queuedSend.ts'
import type { Message, Run, Turn } from '../api/types.ts'
import { startingSend } from './startingSend.ts'

const turn = (extra: Partial<Turn> = {}) =>
  ({
    id: 't1',
    conversation_id: 'c1',
    run_id: 'r1',
    bot_id: 'b1',
    origin: 'web',
    status: 'queued',
    delivery: 'pending',
    unverified: false,
    autoResend: true,
    awaitsStart: false,
    awaitsIdle: true,
    startError: null,
    client_request_id: 'cr1',
    created_at: '2026-09-30T00:00:00Z',
    completed_at: null,
    ...extra,
  }) as Turn

const message = (extra: Partial<Message> = {}) =>
  ({
    id: 'm1',
    conversation_id: 'c1',
    turn_id: 't1',
    bot_id: 'b1',
    role: 'user',
    content: '排隊那句',
    source: 'web',
    incomplete: false,
    group_id: null,
    attachments: [{ id: 'a1', name: 'image.png', mime: 'image/png', size: 10, path: '/a1' }],
    relay_from: null,
    terminal_snapshot: null,
    created_at: '2026-09-30T00:00:00Z',
    ...extra,
  }) as Message

test('queuedSendFor 只認使用者那條，通知與 relay 不算，缺 queue_class 的舊回合照舊算', () => {
  const relay = turn({ id: 'tr', queue_class: 'relay', created_at: '2026-09-30T00:00:01Z' })
  const daemon = turn({ id: 'td', queue_class: 'daemon', created_at: '2026-09-30T00:00:02Z' })
  const msgs = [
    message({ id: 'mr', turn_id: 'tr', content: '別的 bot 的話' }),
    message({ id: 'md', turn_id: 'td', content: 'daemon 通知' }),
  ]
  assert.equal(queuedSendFor({ turns: { b1: { tr: relay, td: daemon } }, messages: { b1: msgs } }, 'b1'), null, '只有通知排著：沒有使用者的排隊')
  const both = {
    turns: { b1: { tr: relay, t1: turn({ queue_class: 'user', created_at: '2026-09-30T00:00:03Z' }), td: daemon } },
    messages: { b1: [...msgs, message()] },
  }
  assert.deepEqual(queuedSendFor(both, 'b1'), { turnId: 't1', text: '排隊那句', attachments: ['a1'] }, '兩者都在：顯示使用者自己那筆')
  const legacy = { turns: { b1: { t1: turn({ queue_class: undefined }) } }, messages: { b1: [message()] } }
  assert.equal(queuedSendFor(legacy, 'b1')?.turnId, 't1', '缺欄位維持原行為')
  assert.deepEqual(queuedNoticesFor(both, 'b1'), [
    { turnId: 'tr', lane: 'relay', text: '別的 bot 的話' },
    { turnId: 'td', lane: 'daemon', text: 'daemon 通知' },
  ])
  assert.deepEqual(queuedNoticesFor(legacy, 'b1'), [])
})

test('queuedSendFor projects only an awaits_idle queued turn and its user message', () => {
  const state = {
    turns: { b1: { t1: turn(), t2: turn({ id: 't2', awaitsIdle: false, awaitsStart: true }) } },
    messages: { b1: [message()] },
  }
  assert.deepEqual(queuedSendFor(state, 'b1'), { turnId: 't1', text: '排隊那句', attachments: ['a1'] })
  assert.equal(queuedSendFor(state, 'b2'), null)
  assert.equal(queuedSendFor({ ...state, turns: { b1: { t1: turn({ status: 'in_flight' }) } } }, 'b1'), null)
})

test('bot 沒在跑時收下的訊息：沒有 run 或還在啟動時是「等啟動」，run 在跑時就是一般排隊', () => {
  const waiting = (id: string, at: string) => turn({ id, awaitsStart: true, awaitsIdle: false, created_at: at })
  const turns = { b1: { t3: turn({ id: 't3', created_at: '2026-09-30T00:00:03Z' }), t2: waiting('t2', '2026-09-30T00:00:02Z'), t1: waiting('t1', '2026-09-30T00:00:01Z') } }
  const messages = { b1: [message()] }
  const shown = (run: Partial<Run> | null) => ({
    queued: queuedSendsFor({ turns, messages, runs: { b1: run as Run | null } }, 'b1').map((q) => q.turnId),
    starting: startingSend(turns.b1, messages.b1, run?.state === 'running')?.turnId ?? null,
  })
  assert.deepEqual(shown({ state: 'running' }), { queued: ['t1', 't2', 't3'], starting: null })
  assert.deepEqual(shown({ state: 'starting' }), { queued: ['t3'], starting: 't1' })
  assert.deepEqual(shown(null), { queued: ['t3'], starting: 't1' })
})
