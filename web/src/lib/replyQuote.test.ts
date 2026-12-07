import test from 'node:test'
import assert from 'node:assert/strict'
import { clampQuote, localClock, singleLine, trackingTitle } from './replyQuote'

test('clamp counts characters, not bytes, and caps a selection at 1000', () => {
  assert.equal(clampQuote('字'.repeat(1000)), '字'.repeat(1000))
  assert.equal(clampQuote('字'.repeat(1001)), `${'字'.repeat(1000)}…`)
  assert.equal(clampQuote('  x  '), 'x')
})

test('a reply pointer is the first non-empty line, clipped at 80 characters with an ellipsis', () => {
  assert.equal(singleLine('\n  \n第一行\n第二行', 80), '第一行')
  assert.equal(singleLine('字'.repeat(80), 80), '字'.repeat(80))
  assert.equal(singleLine('字'.repeat(81), 80), `${'字'.repeat(80)}…`)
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
