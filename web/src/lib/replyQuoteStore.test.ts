import test from 'node:test'
import assert from 'node:assert/strict'
import { parseReplyQuotes, withReplyQuote, withoutReplyQuote } from './replyQuoteStore'

const q = { message_id: 'm1', who: 'assistant' as const, when: '09:54', quote: '先拆 API' }

test('a quote is kept per bot and replaced, never stacked', () => {
  const one = withReplyQuote({}, 'bot-a', q)
  const two = withReplyQuote(one, 'bot-a', { ...q, message_id: 'm2', quote: '另一段' })
  assert.deepEqual(two, { 'bot-a': { ...q, message_id: 'm2', quote: '另一段' } })
  assert.deepEqual(withReplyQuote(two, 'bot-b', q)['bot-a'], two['bot-a'])
})

test('clearing one bot leaves the others alone and a missing bot is a no-op', () => {
  const map = withReplyQuote(withReplyQuote({}, 'bot-a', q), 'bot-b', q)
  assert.deepEqual(Object.keys(withoutReplyQuote(map, 'bot-a')), ['bot-b'])
  assert.equal(withoutReplyQuote(map, 'nope'), map)
})

test('the stored form survives a reload and drops anything malformed', () => {
  const raw = JSON.stringify({ 'bot-a': q, 'bot-b': { message_id: 1 }, 'bot-c': { message_id: 'x', quote: '' }, 'bot-d': 'junk' })
  assert.deepEqual(parseReplyQuotes(raw), { 'bot-a': q })
  assert.deepEqual(parseReplyQuotes(null), {})
  assert.deepEqual(parseReplyQuotes('{bad'), {})
  assert.deepEqual(parseReplyQuotes(JSON.stringify(['x'])), {})
})
