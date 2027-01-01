import test from 'node:test'
import assert from 'node:assert/strict'
import { json, seed, turn } from './unreadTurn.harness.ts'
import { routeDaemon } from './storeEnv.harness.ts'
import { dispatchFrameForTest, useStore } from './store.ts'
import { countUnreadTurns } from './unread.ts'
import { toMessagesPage } from '../api/normalize.ts'
import { isBotReport, reportTurnIds, type ReportScope } from '../lib/botReport.ts'
import { CHILD_ALERT_MARK, groupChildNotices, RESULT_NOTICE_MARK } from '../lib/childNotice.ts'

const TOP: ReportScope = { expertMember: false, parentId: null }
const MEMBER: ReportScope = { expertMember: true, parentId: null }
const CHILD: ReportScope = { expertMember: false, parentId: 'parent' }
const TRACKED = 'relay-request:r1'

let seq = 0
const raw = (id: string, turnId: string, role: string, relayFrom: string | null, content = 'text') => {
  seq += 1
  return {
    id, conversation_id: 'c', turn_id: turnId, bot_id: 'b1', role, content, source: role === 'user' ? 'web' : 'hook',
    incomplete: 0, relay_from: relayFrom, seq, created_at: new Date(Date.UTC(2027, 0, 1, 0, 0, seq)).toISOString(),
  }
}
const pair = (turnId: string, from: string | null, content?: string) => [raw(`u-${turnId}`, turnId, 'user', from, content), raw(`a-${turnId}`, turnId, 'assistant', null)]
const pageOf = (messages: unknown[], turns: unknown[]) => toMessagesPage({ messages, turns, has_more: false }, 'b1').messages
const folded = (messages: ReturnType<typeof pageOf>, turnId: string, scope: ReportScope, inFlight: string | null = null) =>
  isBotReport(messages.find((m) => m.id === `a-${turnId}`)!, reportTurnIds(messages, inFlight, scope))

test('1, 2: a plain push to a manager stays whole, also after newer bot messages', () => {
  const list = pageOf([...pair('t1', 'm'), ...pair('t2', 'm'), ...pair('t3', 'm'), ...pair('t4', 'm')], ['t1', 't2', 't3', 't4'].map((id) => turn(id, 'completed', 'web-1')))
  assert.equal(folded(list.slice(0, 2), 't1', TOP), false)
  assert.equal(folded(list, 't1', TOP), false)
  assert.equal(countUnreadTurns(list, undefined, false), 4)
})

test('3, 4, 5: a tracked request folds for any bot, a plain push folds for an expert member', () => {
  const tracked = pageOf(pair('t1', 'm'), [turn('t1', 'completed', TRACKED)])
  assert.equal(folded(tracked, 't1', TOP), true)
  assert.equal(folded(tracked, 't1', MEMBER), true)
  const plain = pageOf(pair('t1', 'mgr'), [turn('t1', 'completed', 'web-1')])
  assert.equal(folded(plain, 't1', MEMBER), true)
  for (const list of [tracked, plain]) {
    assert.equal(countUnreadTurns(list, undefined, true), 0)
    assert.equal(countUnreadTurns(list, undefined, false), 1)
  }
})

test('6, 7: a child folds for its parent only, a classic top-level bot does not fold a plain push', () => {
  const turns = [turn('t1', 'completed', 'web-1')]
  assert.equal(folded(pageOf(pair('t1', 'parent'), turns), 't1', CHILD), true)
  assert.equal(folded(pageOf(pair('t1', 'other'), turns), 't1', CHILD), false)
  assert.equal(folded(pageOf(pair('t1', 'other'), turns), 't1', TOP), false)
})

test('8: a daemon notice stays whole for every kind of bot and its grouping is unchanged', () => {
  const list = pageOf(
    [...pair('t1', 'parent', `${RESULT_NOTICE_MARK}，不是新請求]\nok`), ...pair('t2', 'parent', `${CHILD_ALERT_MARK}子 agent x 已完成一個回合。`)],
    [turn('t1', 'completed', TRACKED), turn('t2', 'completed', TRACKED)],
  )
  for (const scope of [TOP, MEMBER, CHILD]) for (const id of ['t1', 't2']) assert.equal(folded(list, id, scope), false)
  assert.deepEqual(groupChildNotices(list).map((r) => r.kind), ['message', 'message', 'notices', 'message'])
})

test('9, 10, 13, 14: in flight, user typed, unknown turn and a later supplement', () => {
  const turns = [turn('t1', 'completed', TRACKED)]
  const list = pageOf(pair('t1', 'm'), turns)
  assert.equal(folded(list, 't1', TOP, 't1'), false)
  assert.equal(folded(list, 't1', TOP, null), true)
  assert.equal(folded(pageOf([...pair('t1', 'm'), raw('h', 't1', 'user', null)], turns), 't1', TOP), false)
  assert.equal(folded(pageOf(pair('t1', 'm'), []), 't1', TOP), false)
  assert.equal(folded(pageOf(pair('t1', 'm'), [turn('t1', 'completed', null)]), 't1', TOP), false)
  assert.equal(folded(pageOf([...pair('t1', 'm'), raw('s', 't1', 'user', 'other')], turns), 't1', TOP), true)
})

test('11, 12: a load-earlier page keeps the tracked mark although its turns are not stored', async () => {
  seed()
  const [old1, old2, old3, old4] = [...pair('t1', 'm'), ...pair('t2', 'm')]
  const newer = pair('t9', null)
  useStore.setState({ messages: { b1: pageOf(newer, [turn('t9', 'completed', 'web-9')]) }, moreMessages: { b1: true } })
  routeDaemon(() => json({ messages: [old1, old2, old3, old4], turns: [turn('t1', 'completed', TRACKED), turn('t2', 'completed', 'web-2')], has_more: false }))
  await useStore.getState().loadEarlierMessages('b1')
  const list = useStore.getState().messages.b1
  assert.equal(list.length, 6)
  assert.equal(folded(list, 't1', TOP), true)
  assert.equal(folded(list, 't2', TOP), false)
})

test('11: a live tracked turn still folds after more than 50 newer turns, whichever frame came first', () => {
  for (const messageFirst of [true, false]) {
    seed()
    const frame = (type: string, data: unknown) => dispatchFrameForTest({ type, data })
    const [ask, answer] = pair('t000', 'm')
    const sendAsk = () => frame('message_added', { bot_id: 'b1', message: ask })
    if (messageFirst) sendAsk()
    frame('turn_updated', { bot_id: 'b1', turn: turn('t000', 'in_flight', TRACKED) })
    if (!messageFirst) sendAsk()
    frame('message_added', { bot_id: 'b1', message: answer })
    frame('turn_updated', { bot_id: 'b1', turn: turn('t000', 'completed', TRACKED) })
    for (let i = 1; i <= 60; i++) frame('turn_updated', { bot_id: 'b1', turn: turn(`t${String(i).padStart(3, '0')}`, 'completed', 'web-1') })
    assert.equal(useStore.getState().turns.b1.t000, undefined)
    frame('message_added', { bot_id: 'b1', message: { ...ask, content: 'edited' } })
    const list = useStore.getState().messages.b1
    assert.equal(list[0].content, 'edited')
    assert.equal(folded(list, 't000', TOP), true)
  }
})

test('a state snapshot marks a held relayed message whose turn frame was missed', async () => {
  seed()
  const messages = pageOf(pair('t1', 'm'), [])
  useStore.setState({ messages: { b1: messages }, loadedBots: { b1: true }, selectedBotId: 'b1' })
  assert.equal(folded(messages, 't1', TOP), false)
  routeDaemon((req) =>
    req.path.endsWith('/state')
      ? json({ daemon_seq: 1, hosts: [], projects: [{ id: 'p1', label: 'p', path: '/p' }], bots: [{ id: 'b1', name: 'b1', project_id: 'p1', kind: 'claude' }], runs: [], turns: [{ ...turn('t1', 'completed', TRACKED), bot_id: 'b1' }] })
      : json({ messages: [], turns: [], has_more: false }),
  )
  await useStore.getState().refreshState()
  assert.equal(folded(useStore.getState().messages.b1, 't1', TOP), true)
})
