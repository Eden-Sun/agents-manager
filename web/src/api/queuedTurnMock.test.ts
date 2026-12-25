import test, { after, before } from 'node:test'
import assert from 'node:assert/strict'
import { MockTransport } from './mock.ts'
import { useManualMockClock } from './mockClock.ts'
import { ApiError } from './types.ts'

before(() => void useManualMockClock(true))
after(() => void useManualMockClock(false))

test('mock 三條佇列：queued_turn 先取使用者那條，relay 排隊可撤回', async () => {
  const mock = new MockTransport()
  const internals = mock as unknown as {
    bots: { id: string; name: string; project_id: string }[]
    turns: { id: string; bot_id: string; queue_class?: string; status: string; awaits_idle?: number; created_at: string; conversation_id: string }[]
    messages: { turn_id: string | null; relay_from?: string | null }[]
    conv: (botId: string) => string
    addMessage: (m: Record<string, unknown>) => { id: string }
  }
  const botId = internals.bots.find((bot) => bot.name === 'am-claude')!.id
  const other = internals.bots.find((bot) => bot.id !== botId)!
  const conv = internals.conv(botId)
  const seed = (id: string, lane: string, agoSec: number) => {
    internals.turns.push({ id, bot_id: botId, queue_class: lane, status: 'queued', awaits_idle: 1, created_at: new Date(Date.now() - agoSec * 1000).toISOString(), conversation_id: conv })
  }
  seed('lane-relay', 'relay', 30)
  seed('lane-daemon', 'daemon', 20)
  seed('lane-user', 'user', 10)
  internals.addMessage({ conversation_id: conv, turn_id: 'lane-relay', bot_id: botId, role: 'user', content: 'relay 排隊那則', source: 'web', incomplete: 0, relay_from: other.id })
  const snapshot = await mock.request('GET', '/state') as { projects: { bots: { id: string; queued_turn?: { id: string; queue_class?: string } | null }[] }[] }
  const projected = snapshot.projects.flatMap((project) => project.bots).find((bot) => bot.id === botId)?.queued_turn
  assert.equal(projected?.id, 'lane-user', 'queued_turn 先送使用者那條，不是先排的 relay')
  assert.equal(projected?.queue_class, 'user')
  await mock.request('POST', '/turns/lane-relay/withdraw')
  assert.equal(internals.turns.find((t) => t.id === 'lane-relay')?.status, 'failed', 'relay 排隊可撤回')
  assert.equal(internals.turns.find((t) => t.id === 'lane-user')?.status, 'queued', '使用者的排隊沒被動到')
})

test('mock prompt persists up to 3 awaits_idle turns in FIFO order, rejects a 4th with oldest turn_id, and withdraws or sends any one', async () => {
  const mock = new MockTransport()
  const internals = mock as unknown as {
    bots: { id: string; name: string }[]
    runs: unknown[]
    turns: unknown[]
    messages: { role: string; content: string }[]
  }
  const botId = internals.bots.find((bot) => bot.name === 'am-claude')!.id
  internals.runs.push({ id: 'r1', bot_id: botId, state: 'running', agent_status: 'working' })

  const q1 = await mock.request('POST', `/bots/${botId}/prompt`, {
    text: 'first queued',
    client_request_id: 'queued-1',
    attachments: ['a1', 'a2'],
    queue_if_busy: true,
  }) as { turn_id: string; message_id: string; delivery: string }
  const q2 = await mock.request('POST', `/bots/${botId}/prompt`, {
    text: 'second queued',
    client_request_id: 'queued-2',
    queue_if_busy: true,
  }) as { turn_id: string; delivery: string }
  const q3 = await mock.request('POST', `/bots/${botId}/prompt`, {
    text: 'third queued',
    client_request_id: 'queued-3',
    queue_if_busy: true,
  }) as { turn_id: string; delivery: string }
  assert.equal(q1.delivery, 'queued')
  assert.equal(q2.delivery, 'queued')
  assert.equal(q3.delivery, 'queued')

  await assert.rejects(
    () => mock.request('POST', `/bots/${botId}/prompt`, { text: 'fourth queued', client_request_id: 'queued-4', queue_if_busy: true }),
    (error: unknown) =>
      error instanceof ApiError &&
      error.status === 409 &&
      error.body.reason === 'queue_slot_taken' &&
      error.body.limit === 3 &&
      error.body.queued === 3 &&
      error.body.turn_id === q1.turn_id,
  )

  const snapshot = await mock.request('GET', '/state') as {
    projects: { bots: { id: string; queued_turn?: { id: string; awaits_idle: number } | null; queued_turns?: { id: string }[] }[] }[]
  }
  const botSnap = snapshot.projects.flatMap((project) => project.bots).find((bot) => bot.id === botId)
  assert.equal(botSnap?.queued_turn?.id, q1.turn_id)
  assert.equal(botSnap?.queued_turn?.awaits_idle, 1)
  assert.deepEqual(botSnap?.queued_turns?.map((t) => t.id), [q1.turn_id, q2.turn_id, q3.turn_id])

  assert.deepEqual(await mock.request('POST', `/turns/${q2.turn_id}/withdraw`), { text: 'second queued', attachments: [] })
  const afterWithdraw = await mock.request('GET', '/state') as { projects: { bots: { id: string; queued_turns?: { id: string }[] }[] }[] }
  assert.deepEqual(afterWithdraw.projects.flatMap((p) => p.bots).find((b) => b.id === botId)?.queued_turns?.map((t) => t.id), [q1.turn_id, q3.turn_id])

  await mock.request('POST', `/turns/${q3.turn_id}/send-now`, { expect_run_id: 'r1' })
  const afterSendNow = await mock.request('GET', '/state') as { projects: { bots: { id: string; queued_turns?: { id: string }[] }[] }[] }
  assert.deepEqual(afterSendNow.projects.flatMap((p) => p.bots).find((b) => b.id === botId)?.queued_turns?.map((t) => t.id), [q1.turn_id])

  assert.deepEqual(await mock.request('POST', `/turns/${q1.turn_id}/withdraw`), { text: 'first queued', attachments: ['a1', 'a2'] })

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

test('mock send-now：只收使用者排隊那則、要對上 run，送一次後再按回 409', async () => {
  const mock = new MockTransport()
  const internals = mock as unknown as {
    bots: { id: string; name: string }[]
    turns: { id: string; bot_id: string; queue_class?: string; status: string; awaits_idle?: number; created_at: string; conversation_id: string }[]
    conv: (botId: string) => string
    addMessage: (m: Record<string, unknown>) => { id: string }
    runs: { id: string; bot_id: string; state: string; agent_status?: string }[]
  }
  const botId = internals.bots.find((bot) => bot.name === 'am-claude')!.id
  for (const run of internals.runs) if (run.bot_id === botId) run.state = 'exited'
  const runId = 'sn-run'
  internals.runs.push({ id: runId, bot_id: botId, state: 'running', agent_status: 'working' })
  const conv = internals.conv(botId)
  internals.turns.push({ id: 'sn-user', bot_id: botId, queue_class: 'user', status: 'queued', awaits_idle: 1, created_at: new Date().toISOString(), conversation_id: conv })
  internals.addMessage({ conversation_id: conv, turn_id: 'sn-user', bot_id: botId, role: 'user', content: '現在就送這句', source: 'web', incomplete: 0 })
  await assert.rejects(
    () => mock.request('POST', '/turns/sn-user/send-now', { expect_run_id: 'wrong-run' }),
    (error: unknown) => error instanceof ApiError && error.status === 409 && error.body.reason === 'superseded_run',
  )
  assert.equal(internals.turns.find((t) => t.id === 'sn-user')?.status, 'queued')
  await mock.request('POST', '/turns/sn-user/send-now', { expect_run_id: runId })
  assert.equal(internals.turns.find((t) => t.id === 'sn-user')?.status, 'failed')
  await assert.rejects(
    () => mock.request('POST', '/turns/sn-user/send-now', { expect_run_id: runId }),
    (error: unknown) => error instanceof ApiError && error.status === 409 && error.body.reason === 'turn_not_queued',
  )
})
