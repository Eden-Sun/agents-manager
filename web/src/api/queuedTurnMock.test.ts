import test, { after, before } from 'node:test'
import assert from 'node:assert/strict'
import { MockTransport } from './mock.ts'
import { useManualMockClock } from './mockClock.ts'
import { ApiError } from './types.ts'

before(() => void useManualMockClock(true))
after(() => void useManualMockClock(false))

test('mock 三條佇列：queued_turn 先取使用者那條，send-queued-now 只送使用者那則且只送一次', async () => {
  const mock = new MockTransport()
  const internals = mock as unknown as {
    bots: { id: string; name: string }[]
    turns: { id: string; queue_class?: string; status: string }[]
    messages: { turn_id: string | null; sent_via?: string | null }[]
  }
  const botId = internals.bots.find((bot) => bot.name === 'am-claude')!.id
  mock.queuedLanesScene(botId)
  const lanes = internals.turns.filter((t) => t.status === 'queued').map((t) => t.queue_class).sort()
  assert.deepEqual(lanes, ['daemon', 'relay', 'user'])
  const snapshot = await mock.request('GET', '/state') as { projects: { bots: { id: string; queued_turn?: { id: string; queue_class?: string } | null }[] }[] }
  const projected = snapshot.projects.flatMap((project) => project.bots).find((bot) => bot.id === botId)?.queued_turn
  assert.equal(projected?.queue_class, 'user', 'queued_turn 先送使用者那條')
  await assert.rejects(
    () => mock.request('POST', `/bots/${botId}/send-queued-now`, { expect_run_id: 'wrong-run' }),
    (error: unknown) => error instanceof ApiError && error.status === 409 && error.body.reason === 'run mismatch',
  )
  await mock.request('POST', `/bots/${botId}/send-queued-now`, {})
  const sentMsg = internals.messages.find((m) => m.sent_via === 'send_now')
  assert.ok(sentMsg, '使用者那則被送出')
  assert.equal(internals.turns.find((t) => t.id === sentMsg!.turn_id)?.status, 'in_flight')
  assert.equal(internals.turns.filter((t) => t.status === 'queued').length, 2, '通知與 relay 還排著')
  await assert.rejects(
    () => mock.request('POST', `/bots/${botId}/send-queued-now`, {}),
    (error: unknown) => error instanceof ApiError && error.status === 409 && error.body.reason === 'nothing_queued',
    '再按一次：沒有東西可送，不重送',
  )
})

test('mock prompt persists one awaits_idle turn, rejects a second slot, and withdraws with text and attachment IDs', async () => {
  const mock = new MockTransport()
  const internals = mock as unknown as {
    bots: { id: string; name: string }[]
    runs: unknown[]
    turns: unknown[]
    messages: { role: string; content: string }[]
  }
  const botId = internals.bots.find((bot) => bot.name === 'am-claude')!.id
  internals.runs.push({ id: 'r1', bot_id: botId, state: 'running', agent_status: 'working' })

  const queued = await mock.request('POST', `/bots/${botId}/prompt`, {
    text: 'queued text',
    client_request_id: 'queued',
    attachments: ['a1', 'a2'],
    queue_if_busy: true,
  }) as { turn_id: string; message_id: string; delivery: string }
  assert.equal(queued.delivery, 'queued')
  await assert.rejects(
    () => mock.request('POST', `/bots/${botId}/prompt`, { text: 'second queued', client_request_id: 'second', queue_if_busy: true }),
    (error: unknown) => error instanceof ApiError && error.status === 409 && error.body.reason === 'queue_slot_taken' && error.body.turn_id === queued.turn_id,
  )

  const snapshot = await mock.request('GET', '/state') as { projects: { bots: { id: string; queued_turn?: { id: string; awaits_idle: number } | null }[] }[] }
  const projected = snapshot.projects.flatMap((project) => project.bots).find((bot) => bot.id === botId)?.queued_turn
  assert.equal(projected?.id, queued.turn_id)
  assert.equal(projected?.awaits_idle, 1)

  assert.deepEqual(await mock.request('POST', `/turns/${queued.turn_id}/withdraw`), { text: 'queued text', attachments: ['a1', 'a2'] })

  internals.turns.push({
    id: 'active',
    conversation_id: 'c1',
    run_id: 'r1',
    bot_id: botId,
    origin: 'web',
    status: 'in_flight',
    delivery: 'ok',
    client_request_id: 'active',
    created_at: '2026-09-30T00:00:00Z',
    completed_at: null,
  })
  const queuedWhileInFlight = await mock.request('POST', `/bots/${botId}/prompt`, {
    text: 'queued behind in-flight',
    client_request_id: 'queued-while-in-flight',
    queue_if_busy: true,
  }) as { delivery: string }
  assert.equal(queuedWhileInFlight.delivery, 'queued')
  const activeTurn = internals.turns.find((turn) => (turn as { id: string }).id === 'active') as { status: string }
  assert.equal(activeTurn.status, 'in_flight', 'queue_if_busy must leave the active turn alone')
  assert.equal(internals.messages.some((message) => message.content.includes('被插隊送出打斷')), false)
})
