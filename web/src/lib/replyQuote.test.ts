import test from 'node:test'
import assert from 'node:assert/strict'
import { clampQuote, isShortMessage, localClock, segmentMessage, singleLine, trackingTitle, wholeMessageQuote } from './replyQuote'

test('a one-paragraph message of at most 200 characters is quoted whole', () => {
  assert.equal(isShortMessage('好，照這樣改'), true)
  assert.equal(isShortMessage('字'.repeat(200)), true)
  assert.equal(isShortMessage('字'.repeat(201)), false)
  assert.equal(isShortMessage('第一段\n\n第二段'), false)
  assert.equal(isShortMessage('一行\n第二行'), false)
})

test('a whole-message quote keeps the first 200 characters with an ellipsis', () => {
  assert.equal(wholeMessageQuote('a'.repeat(200)), 'a'.repeat(200))
  assert.equal(wholeMessageQuote('a'.repeat(205)), `${'a'.repeat(200)}…`)
})

test('clamp counts characters, not bytes, and caps a selection at 1000', () => {
  assert.equal(clampQuote('字'.repeat(1000)), '字'.repeat(1000))
  assert.equal(clampQuote('字'.repeat(1001)), `${'字'.repeat(1000)}…`)
  assert.equal(clampQuote('  x  '), 'x')
})

test('segments are paragraphs, list items, table rows and code blocks, with the whole message left to the picker', () => {
  const text = [
    '先看結論。',
    '還要補充一句',
    '',
    '- 第一項',
    '  接續的行',
    '- 第二項',
    '',
    '| 欄 | 值 |',
    '| --- | --- |',
    '| a | 1 |',
    '',
    '```ts',
    'const x = 1',
    '```',
    '最後一段',
  ].join('\n')
  assert.deepEqual(segmentMessage(text), [
    { kind: 'paragraph', text: '先看結論。\n還要補充一句' },
    { kind: 'list', text: '第一項\n接續的行' },
    { kind: 'list', text: '第二項' },
    { kind: 'row', text: '| 欄 | 值 |' },
    { kind: 'row', text: '| a | 1 |' },
    { kind: 'code', text: 'const x = 1' },
    { kind: 'paragraph', text: '最後一段' },
  ])
})

test('an unterminated code block still yields its text', () => {
  assert.deepEqual(segmentMessage('```\nline'), [{ kind: 'code', text: 'line' }])
})

test('a card line is the first non-empty line, clipped', () => {
  assert.equal(singleLine('\n  \n第一行\n第二行', 10), '第一行')
  assert.equal(singleLine('字'.repeat(12), 5), '字字字字字…')
})

test('a tracking title is the first line capped at 80 characters', () => {
  assert.equal(trackingTitle('第一行\n第二行'), '第一行')
  assert.equal(trackingTitle('字'.repeat(100)).length, 80)
})

test('the quote clock is the clock in the user timezone, and other days carry the date', () => {
  const zone = 'Asia/Taipei'
  const now = Date.parse('2026-12-05T10:00:00Z')
  assert.equal(localClock('2026-12-05T01:54:00Z', now, zone), '09:54')
  assert.equal(localClock('2026-12-04T23:10:00Z', now, zone), '07:10')
  assert.equal(localClock('2026-12-04T10:00:00Z', now, zone), '2026-12-04 18:00')
  assert.equal(localClock('not a date', now, zone), '')
})
