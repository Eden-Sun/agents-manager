import test from 'node:test'
import assert from 'node:assert/strict'
import { reset, routeDaemon } from './storeEnv.harness.ts'
import type { Bot, Project, Turn } from '../api/types.ts'

const { useStore, composerState } = await import('./store.ts')
const { STEER_UNKNOWN_NOTICE } = await import('./deliveryUnknown.ts')
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200 })

const bot = { id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' } as Bot
const project = { id: 'p1', path: '/p1', label: 'p1', host: 'local' } as Project
const inFlight = (delivery: Turn['delivery']) =>
  ({
    id: 't1',
    conversation_id: 'c1',
    run_id: 'r1',
    bot_id: 'b1',
    origin: 'web',
    status: 'in_flight',
    delivery,
    unverified: false,
    autoResend: true,
    awaitsStart: false,
    awaitsIdle: false,
    startError: null,
    client_request_id: 'cr0',
    created_at: '2026-12-04T00:00:00Z',
    completed_at: null,
  }) as Turn

function seed(delivery: Turn['delivery'] = 'ok') {
  reset()
  useStore.setState({
    bots: [bot],
    projects: [project],
    runs: { b1: { id: 'r1', state: 'running', agent_status: 'working' } as never },
    turns: { b1: { t1: inFlight(delivery) } },
    messages: {},
    drafts: {},
  })
}

function respondWith(body: Record<string, unknown>) {
  routeDaemon((req) => (req.method === 'POST' ? json(body) : json({})))
}

test('steered + unknown：不鎖輸入框、進行中回合的 delivery 不變，只提示一句（不確定有沒有送到）', async () => {
  seed('ok')
  respondWith({ turn_id: 't1', message_id: 'm2', delivery: 'unknown', send_now: 'steered' })
  const ok = await useStore.getState().sendPrompt('b1', '改方向', [], true, false, undefined, true)
  assert.equal(ok, true)
  const s = useStore.getState()
  assert.equal(s.turns.b1.t1.delivery, 'ok', '進行中回合的 delivery 不被改寫')
  const c = composerState(s, 'b1')
  assert.equal(c.unknownTurnId, null, '不鎖')
  assert.equal(c.disabled, false)
  assert.ok(s.notices.some((n) => n.text === STEER_UNKNOWN_NOTICE), '有一句不確定的提示')
})

test('steered + unverified：不鎖、不改回合、不跳不確定的提示', async () => {
  seed('ok')
  respondWith({ turn_id: 't1', message_id: 'm2', delivery: 'unverified', send_now: 'steered' })
  const ok = await useStore.getState().sendPrompt('b1', '改方向', [], true, false, undefined, true)
  assert.equal(ok, true)
  const s = useStore.getState()
  assert.equal(s.turns.b1.t1.delivery, 'ok')
  assert.equal(composerState(s, 'b1').unknownTurnId, null)
  assert.equal(s.notices.some((n) => n.text === STEER_UNKNOWN_NOTICE), false)
})

test('一般送出（非 steer）回 unknown 仍然鎖框（行為不變）', async () => {
  seed('ok')
  respondWith({ turn_id: 't2', message_id: 'm3', delivery: 'unknown' })
  await useStore.getState().sendPrompt('b1', '一般一句', [], false, false, undefined, true)
  const c = composerState(useStore.getState(), 'b1')
  assert.equal(c.unknownTurnId, 't2')
})
