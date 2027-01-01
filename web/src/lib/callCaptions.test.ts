import test from 'node:test'
import assert from 'node:assert/strict'
import type { CallTalk, CallTalkLine } from './callTalk'
import { withLiveCaptions, type LiveCaption } from './callCaptions'

const iso = (sec: number) => new Date(Date.UTC(2027, 0, 1) + sec * 1000).toISOString()
const cap = (seq: number, sec: number, text: string, who: LiveCaption['who'] = 'user', after = sec - 0.4): LiveCaption => ({ seq, who, text, after: iso(after), at: iso(sec) })
const row = (id: string, sec: number, text: string, who: CallTalkLine['who'] = 'user'): CallTalkLine => ({ id, at: iso(sec), who, text })
const talk = (lines: CallTalkLine[], open = true): CallTalk => ({ callId: 'c1', startedAt: iso(0), endedAt: open ? null : iso(999), interrupted: false, open, lines })
const view = (t: CallTalk | null, captions: LiveCaption[]) => withLiveCaptions(t, captions).map((l) => `${l.id}${l.live ? '*' : ''} ${l.text}`)

test('live lines show before anything is stored, and nothing changes without them', () => {
  assert.deepEqual(view(null, [cap(1, 1, '嗨')]), ['live:1* 嗨'])
  const stored = talk([row('a', 1, '嗨')])
  assert.equal(withLiveCaptions(stored, []), stored.lines)
})

test('a stored line takes the place of its live line and keeps its key', () => {
  const captions = [cap(1, 1, '幫我看'), cap(2, 2, 'Good bye.', 'claude'), cap(3, 3, '好')]
  assert.deepEqual(view(talk([row('a', 0.8, '幫我看')]), captions), ['live:1 幫我看', 'live:2* Good bye.', 'live:3* 好'])
  assert.deepEqual(view(talk([row('a', 0.8, '幫我看'), row('b', 1.5, 'Good  bye.', 'claude'), row('c', 2.9, '好')]), captions), ['live:1 幫我看', 'live:2 Good  bye.', 'live:3 好'])
})

test('the same words said twice stay two lines', () => {
  const captions = [cap(1, 1, '好'), cap(2, 4, '好')]
  assert.deepEqual(view(talk([row('a', 0.9, '好')]), captions), ['live:1 好', 'live:2* 好'])
  assert.deepEqual(view(talk([row('a', 0.9, '好'), row('b', 3.9, '好')]), captions), ['live:1 好', 'live:2 好'])
  assert.deepEqual(view(talk([row('a', 1, '好')]), [cap(1, 60, '好')]), ['a 好', 'live:1* 好'])
})

test('a half-drawn answer is confirmed by the whole one', () => {
  assert.deepEqual(view(talk([row('a', 2, '好的，我先看一下測試紀錄再說。', 'claude')]), [cap(1, 2, '好的，我先看一下測試', 'claude')]), ['live:1 好的，我先看一下測試紀錄再說。'])
})

test('a line said while the page was away matches by the time between two reads', () => {
  assert.deepEqual(view(talk([row('a', 100, '做完了', 'claude')]), [cap(1, 400, '做完了', 'claude', 90)]), ['live:1 做完了'])
})

test('the order of the screen wins over clocks that differ', () => {
  const captions = [cap(1, 10, '一'), cap(2, 11, '二', 'claude'), cap(3, 12, '三')]
  assert.deepEqual(view(talk([row('a', 12.5, '一')]), captions), ['live:1 一', 'live:2* 二', 'live:3* 三'])
  assert.deepEqual(view(talk([row('c', 8, '三')]), captions), ['live:1* 一', 'live:2* 二', 'live:3 三'])
})

test('the opening line stays where it was', () => {
  assert.deepEqual(view(talk([row('x', 1, '主人你好', 'agm')]), [cap(1, 3, '嗨')]), ['x 主人你好', 'live:1* 嗨'])
})

test('a live line that is never stored goes away', () => {
  const captions = [cap(1, 1, '聽錯的字'), cap(2, 30, '對的字')]
  assert.deepEqual(view(talk([row('b', 30, '對的字')]), captions), ['live:2 對的字'])
  assert.deepEqual(view(talk([row('b', 30, '對的字')], false), [...captions, cap(3, 31, '嗯')]), ['live:2 對的字'])
})
