import assert from 'node:assert/strict'
import test from 'node:test'
import type { Bot } from '../api/types'
import { applyBotRead } from './botReadFrame'

const bot = (id: string, unread?: number): Bot => ({ id, unread, read_mark: null }) as Bot
const frame = (bot_id: string, unread: number) => ({ bot_id, unread, read_mark: { at: '2026-12-23T00:00:00Z', id: 'm9', seq: 9 } })
const never = () => false
const none = new Set<string>()

test('bot_read 就地套用：只改那顆 bot 的 read_mark 與未讀，其他 bot 保持同一個物件', () => {
  const bots = [bot('b1', 3), bot('b2', 2)]
  const out = applyBotRead(bots, { b1: 3, b2: 2 }, frame('b1', 0), never, none)
  assert.ok(out)
  assert.deepEqual(out.bots[0].read_mark, { at: '2026-12-23T00:00:00Z', id: 'm9', seq: 9 })
  assert.equal(out.bots[0].unread, 0)
  assert.equal(out.bots[1], bots[1])
  assert.deepEqual(out.botUnread, { b2: 2 })
})

test('bot_read 的未讀數沒變：不產生新的 botUnread', () => {
  const out = applyBotRead([bot('b1', 1)], { b1: 1 }, frame('b1', 1), never, none)
  assert.ok(out)
  assert.equal(out.botUnread, null)
})

test('正在看、或自己還有沒送出的已讀：未讀數不被別的分頁的 bot_read 蓋掉', () => {
  assert.equal(applyBotRead([bot('b1')], { b1: 2 }, frame('b1', 5), (id) => id === 'b1', none)?.botUnread, null)
  assert.equal(applyBotRead([bot('b1')], { b1: 2 }, frame('b1', 5), never, new Set(['b1']))?.botUnread, null)
})

test('不認得的 bot 或殘缺的 payload：回 null，由呼叫端退回整份重抓', () => {
  assert.equal(applyBotRead([bot('b1')], {}, frame('b9', 0), never, none), null)
  assert.equal(applyBotRead([bot('b1')], {}, { bot_id: 'b1', unread: 0 }, never, none), null)
  assert.equal(applyBotRead([bot('b1')], {}, { bot_id: 'b1', read_mark: { at: 'x', id: '' } }, never, none), null)
  assert.equal(applyBotRead([bot('b1')], {}, null, never, none), null)
})
