import test from 'node:test'
import assert from 'node:assert/strict'
import type { Message } from '../api/types'
import { isBotReport, reportPreview, reportTurnIds } from './botReport'

const m = (over: Partial<Message>): Message =>
  ({ id: 'm', conversation_id: 'c', turn_id: 't', role: 'user', content: 'x', source: 'web', incomplete: false, group_id: null, attachments: [], relay_from: null, terminal_snapshot: null, created_at: '2026-12-23T00:00:00Z', ...over }) as Message

const convo = [
  m({ id: 'u1', turn_id: 'relay', relay_from: 'lead' }),
  m({ id: 'a1', turn_id: 'relay', role: 'assistant' }),
  m({ id: 'u2', turn_id: 'human' }),
  m({ id: 'a2', turn_id: 'human', role: 'assistant' }),
  m({ id: 'u3', turn_id: 'mixed', relay_from: 'lead' }),
  m({ id: 'u4', turn_id: 'mixed' }),
  m({ id: 'a3', turn_id: 'mixed', role: 'assistant' }),
  m({ id: 'u5', turn_id: 'live', relay_from: 'lead' }),
  m({ id: 'a4', turn_id: 'live', role: 'assistant' }),
  m({ id: 'a5', turn_id: null, role: 'assistant' }),
]

const reports = (inFlight: string | null) => {
  const turns = reportTurnIds(convo, inFlight)
  return convo.filter((x) => isBotReport(x, turns)).map((x) => x.id)
}

test('only the answer to a turn started by another bot is a report', () => {
  assert.deepEqual(reports(null), ['a1', 'a4'])
})

test('a turn the user also wrote into is not a report', () => {
  assert.equal(reports(null).includes('a3'), false)
})

test('the turn still in flight is not a report until it ends', () => {
  assert.deepEqual(reports('live'), ['a1'])
  assert.deepEqual(reports('relay'), ['a4'])
})

test('the relay prompt itself and messages without a turn are never reports', () => {
  const turns = reportTurnIds(convo, null)
  assert.equal(isBotReport(convo[0], turns), false)
  assert.equal(isBotReport(convo[9], turns), false)
})

test('a one-line report is not truncated, a longer one is', () => {
  assert.equal(reportPreview('工作 D4 完成').truncated, false)
  const long = reportPreview('【回報 lead】工作 D4 完成：三項都修了\n\n## 細節\n- a\n- b')
  assert.equal(long.truncated, true)
  assert.equal(long.text, '【回報 lead】工作 D4 完成：三項都修了')
  assert.equal(long.length, [...'【回報 lead】工作 D4 完成：三項都修了\n\n## 細節\n- a\n- b'].length)
})

test('the preview line drops markdown markers and is capped at the relay limit', () => {
  assert.equal(reportPreview('## **完成** `abc123`\n細節').text, '完成 abc123')
  assert.equal(reportPreview('\n\n- 第一項做完\n- 第二項').text, '第一項做完')
  const capped = reportPreview('字'.repeat(200))
  assert.equal(capped.truncated, true)
  assert.equal([...capped.text].length, 91)
})
