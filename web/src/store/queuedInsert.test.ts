import test from 'node:test'
import assert from 'node:assert/strict'
import { requests, reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project } from '../api/types.ts'

const { useStore } = await import('./store.ts')
const { insertQueuedNow } = await import('./queuedInsert.ts')
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status })

function seed() {
  reset()
  useStore.setState({
    bots: [{ id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' } as Bot],
    projects: [{ id: 'p1', path: '/p1', label: 'p1', host: 'local' } as Project],
    runs: { b1: { id: 'r1', state: 'running', agent_status: 'working' } as never },
    turns: {},
    messages: {},
    drafts: { 'bot:b1': 'typed meanwhile' },
    notices: [],
  })
}

const sendNowCalls = () => requests.filter((r) => r.method === 'POST' && r.path.endsWith('/turns/t1/send-now'))

test('現在插入成功：送一次 send-now，帶 expect_run_id', async () => {
  seed()
  routeDaemon((req) => (req.path.endsWith('/send-now') ? json({ turn_id: 't2', message_id: 'm2', delivery: 'ok' }) : json({})))
  assert.equal(await insertQueuedNow('b1', 't1', 'r1'), 'sent')
  assert.equal(sendNowCalls().length, 1)
  assert.deepEqual(sendNowCalls()[0].body, { expect_run_id: 'r1' })
  assert.equal(useStore.getState().drafts['bot:b1'], 'typed meanwhile')
})

test('409 已不在排隊：不重試、不動輸入框，重新抓狀態', async () => {
  seed()
  routeDaemon((req) => (req.path.endsWith('/send-now') ? json({ error: 'conflict', reason: 'turn_not_queued', turn_id: 't1' }, 409) : json({})))
  assert.equal(await insertQueuedNow('b1', 't1', 'r1'), 'refused')
  assert.equal(sendNowCalls().length, 1)
  assert.ok(requests.some((r) => r.path.endsWith('/state')), 'refreshes state')
  assert.equal(useStore.getState().drafts['bot:b1'], 'typed meanwhile')
})

test('沒打字就失敗、daemon 放回排隊：說明照舊排隊，輸入框不動', async () => {
  seed()
  routeDaemon((req) => (req.path.endsWith('/send-now') ? json({ error: 'conflict', reason: 'send_now_failed', requeued: true, requeued_turn_id: 't3', detail: 'resume_unverified' }, 409) : json({})))
  assert.equal(await insertQueuedNow('b1', 't1', 'r1'), 'requeued')
  assert.equal(useStore.getState().drafts['bot:b1'], 'typed meanwhile')
  assert.ok(useStore.getState().notices.some((n) => n.text.includes('照舊排隊')))
})

test('連放回排隊都失敗：原文放回輸入框，不遺失', async () => {
  seed()
  routeDaemon((req) => (req.path.endsWith('/send-now') ? json({ error: 'conflict', reason: 'send_now_failed', requeued: false, text: '原本那句', attachments: [], detail: 'maintenance_window' }, 409) : json({})))
  assert.equal(await insertQueuedNow('b1', 't1', 'r1'), 'restored')
  assert.equal(useStore.getState().drafts['bot:b1'], '原本那句\ntyped meanwhile')
})
