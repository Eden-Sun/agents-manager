import test from 'node:test'
import assert from 'node:assert/strict'
import type { QuotaWindow } from '../api/types.ts'
import { claudeGptPool } from './claudeGptPool.ts'

const win = (used: number, resets: string | null, low = false, critical = false): QuotaWindow => ({
  used_pct: used,
  resets_at: resets,
  low,
  critical,
  observed_at: null,
} as QuotaWindow)
const at = '2026-12-06T10:00:00.000Z'

test('兩窗都沒有 Claude·GPT 資料時不出現', () => {
  assert.equal(claudeGptPool(null, undefined), null)
})

test('兩窗都未開始（無 resets_at 且剩餘 100%）：實色滿格、不標瓶頸、沒有外層', () => {
  assert.deepEqual(claudeGptPool(win(0, null), win(0, null)), { notStarted: true, pct: 100, tag: null, window: null, overlay: null })
})

test('只有一窗存在且未開始：同樣視為未開始', () => {
  assert.equal(claudeGptPool(null, win(0, null))?.notStarted, true)
})

test('一窗未開始、另一窗已開始：瓶頸是已開始的那窗', () => {
  const pool = claudeGptPool(win(0, null), win(40, at))
  assert.equal(pool?.notStarted, false)
  assert.equal(pool?.tag, '7d')
  assert.equal(pool?.pct, 60)
})

test('5h 較低：瓶頸為 5h，7d 較高時畫外層', () => {
  const pool = claudeGptPool(win(80, at, true), win(30, at))
  assert.equal(pool?.tag, '5h')
  assert.equal(pool?.pct, 20)
  assert.deepEqual(pool?.overlay, { pct: 70, low: false, critical: false })
})

test('7d 較低：瓶頸為 7d，5h 較高時畫外層並帶上 5h 的 warn／crit', () => {
  const pool = claudeGptPool(win(50, at, true), win(96, at, false, true))
  assert.equal(pool?.tag, '7d')
  assert.equal(pool?.pct, 4)
  assert.deepEqual(pool?.overlay, { pct: 50, low: true, critical: false })
})

test('5h == 7d：瓶頸選 5h（重置較快），兩窗剩餘相等所以不畫外層', () => {
  const pool = claudeGptPool(win(60, at), win(60, at))
  assert.equal(pool?.tag, '5h')
  assert.equal(pool?.pct, 40)
  assert.equal(pool?.overlay, null)
})

test('單窗撞限 0%：只有那窗，剩餘 0、沒有外層', () => {
  const pool = claudeGptPool(win(100, at, true, true), null)
  assert.equal(pool?.tag, '5h')
  assert.equal(pool?.pct, 0)
  assert.equal(pool?.overlay, null)
})

test('瓶頸與另一窗剩餘相等但只有一窗已開始：選已開始的那窗', () => {
  const pool = claudeGptPool(win(0, null), win(0, at))
  assert.equal(pool?.notStarted, false)
  assert.equal(pool?.tag, '7d')
  assert.equal(pool?.pct, 100)
})
