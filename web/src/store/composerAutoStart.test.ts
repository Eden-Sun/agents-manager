import test from 'node:test'
import assert from 'node:assert/strict'
import { composerState, useStore } from './store.ts'

test('排隊提示只在使用者那條有排隊時出現，通知排著不擋輸入框', () => {
  const base = useStore.getState()
  const mk = (turn: Record<string, unknown>) => ({
    ...base,
    connected: true,
    bots: [{ ...({} as (typeof base.bots)[number]), id: 'b1', project_id: 'p1', herdr_session: null }],
    projects: [{ ...({} as (typeof base.projects)[number]), id: 'p1', host: 'local' }],
    runs: { b1: { id: 'r1', bot_id: 'b1', state: 'running', agent_status: 'idle' } as unknown as (typeof base.runs)[string] },
    turns: { b1: { t1: { id: 't1', run_id: 'r1', status: 'queued', awaitsIdle: true, awaitsStart: false, ...turn } as unknown as (typeof base.turns)[string][string] } },
    messages: {},
  })
  const relayOnly = composerState(mk({ queue_class: 'relay' }), 'b1')
  assert.equal(relayOnly.disabled, false)
  assert.equal(relayOnly.queued, false, '只有通知排著：不顯示已有訊息排隊中')
  assert.equal(relayOnly.reason, '')
  const daemonOnly = composerState(mk({ queue_class: 'daemon' }), 'b1')
  assert.equal(daemonOnly.reason, '', 'daemon 通知排著也不擋')
  const userQueued = composerState(mk({ queue_class: 'user' }), 'b1')
  assert.equal(userQueued.queued, true)
  assert.equal(userQueued.reason, '已有訊息排隊中，等它送出後再試')
  const legacy = composerState(mk({}), 'b1')
  assert.equal(legacy.reason, '已有訊息排隊中，等它送出後再試', '缺 queue_class 維持原行為')
})

test('a stopped bot accepts a send and asks for an auto start', () => {
  const base = useStore.getState()
  const state = {
    ...base,
    connected: true,
    bots: [{ ...({} as (typeof base.bots)[number]), id: 'b1', project_id: 'p1', herdr_session: null }],
    projects: [{ ...({} as (typeof base.projects)[number]), id: 'p1', host: 'local' }],
    runs: {},
  }
  const cs = composerState(state, 'b1')
  assert.equal(cs.disabled, false)
  assert.equal(cs.queued, true)
  assert.equal(cs.autoStart, true)
})

test('a stopped bot that already holds a starting send says so instead of starting again', () => {
  const base = useStore.getState()
  const state = {
    ...base,
    connected: true,
    bots: [{ ...({} as (typeof base.bots)[number]), id: 'b1', project_id: 'p1', herdr_session: null }],
    projects: [{ ...({} as (typeof base.projects)[number]), id: 'p1', host: 'local' }],
    runs: {},
    turns: { b1: { t1: { id: 't1', status: 'queued', awaitsStart: true, startError: null } as (typeof base.turns)[string][string] } },
    messages: {},
  }
  const cs = composerState(state, 'b1')
  assert.equal(cs.disabled, false)
  assert.equal(cs.queued, true)
  assert.equal(cs.autoStart, true, 'daemon 在 starting 時也收下 awaits_start，送出帶 start_if_stopped 繼續排隊')
  assert.equal(cs.reason, '啟動中，起來後自動送出')
})
