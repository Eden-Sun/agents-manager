import test from 'node:test'
import assert from 'node:assert/strict'
import { toStatusInfo } from './normalize.ts'
import { contextFigures, contextText } from '../lib/contextSize.ts'

const label = (s: { context_unknown: boolean; context_used_pct: number | null; context_used_tokens: number | null; context_size: number | null }) =>
  s.context_unknown ? null : contextText(contextFigures({ tokens: s.context_used_tokens, pct: s.context_used_pct, size: s.context_size }))

test('遮罩後的讀數（null＋_agm_context_unknown）＝未知，不是 0%', () => {
  const s = toStatusInfo(JSON.stringify({
    _agm_context_unknown: true,
    context_window: { used_percentage: null, total_input_tokens: null, context_window_size: 1_000_000 },
  }))
  assert.ok(s)
  assert.equal(s.context_used_pct, null)
  assert.equal(s.context_used_tokens, null)
  assert.equal(s.context_unknown, true)
  assert.equal(label(s), null)
})

test('真讀數（0 以上）照常顯示，不標未知；舊 daemon 沒有旗標也是 false', () => {
  const real = toStatusInfo(JSON.stringify({
    context_window: { used_percentage: 15, total_input_tokens: 150_000, context_window_size: 1_000_000 },
  }))
  assert.ok(real)
  assert.equal(real.context_unknown, false)
  assert.equal(label(real), '150k · 15%')
  const rounded = toStatusInfo(JSON.stringify({ context_window: { used_percentage: 0, total_input_tokens: 300 } }))
  assert.ok(rounded)
  assert.equal(rounded.context_unknown, false)
  assert.equal(label(rounded), '300 · 0%')
})
