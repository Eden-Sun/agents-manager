import test from 'node:test'
import assert from 'node:assert/strict'
import { toStatusInfo } from './normalize.ts'

const claude = (version: string, ctx: Record<string, unknown>) => toStatusInfo(JSON.stringify({ version, context_window: ctx }))

test('claude 2.1.336：百分比＝token÷視窗（不是 used_percentage），明細同分母', () => {
  const s = claude('2.1.336', { used_percentage: 71, context_window_size: 1_000_000, total_input_tokens: 285_000 })
  assert.ok(s)
  assert.equal(s.context_used_pct, 28.5)
  assert.equal(s.context_used_tokens, 285_000)
  assert.equal(s.context_size, 1_000_000)
})

test('claude 2.1.336 剛壓縮、沒有 token：不顯示 used_percentage 的舊分母，留空', () => {
  const s = claude('2.1.336', { used_percentage: 71, context_window_size: 1_000_000, current_usage: { input_tokens: 0 } })
  assert.ok(s)
  assert.equal(s.context_used_pct, null)
  assert.equal(s.context_used_tokens, null)
})

test('claude 2.1.336：current_usage 加總優先於 total_input_tokens', () => {
  const s = claude('2.1.336', {
    used_percentage: 14,
    context_window_size: 1_000_000,
    total_input_tokens: 999,
    current_usage: { input_tokens: 3_415, cache_read_input_tokens: 140_185 },
  })
  assert.ok(s)
  assert.equal(s.context_used_tokens, 143_600)
  assert.equal(s.context_used_pct, 14.4)
})

test('舊版 claude 2.1.335 有 token 時仍以 token÷視窗算', () => {
  const s = claude('2.1.335', { used_percentage: 37, context_window_size: 1_000_000, total_input_tokens: 374_765 })
  assert.ok(s)
  assert.equal(s.context_used_pct, 37.5)
})

test('舊版 claude 沒有 token：退回 CLI 的 used_percentage', () => {
  const s = claude('2.1.335', { used_percentage: 37, context_window_size: 1_000_000 })
  assert.ok(s)
  assert.equal(s.context_used_pct, 37)
})

test('agy（_agm_statusline）與 codex 的讀數不動', () => {
  const agy = toStatusInfo(JSON.stringify({ _agm_statusline: true, version: '1.5.23', context_window: { used_percentage: 26, total_input_tokens: 263_000, context_window_size: 1_000_000 } }))
  assert.ok(agy)
  assert.equal(agy.context_used_pct, 26)
  const codex = toStatusInfo(JSON.stringify({ context_window: { used_percentage: 17 } }))
  assert.ok(codex)
  assert.equal(codex.context_used_pct, 17)
})
