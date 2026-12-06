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

test('兩窗都未開始（無 resets_at 且剩餘 100%）：notStarted、兩窗都保留、不標瓶頸', () => {
  const pool = claudeGptPool(win(0, null), win(0, null))
  assert.equal(pool?.notStarted, true)
  assert.equal(pool?.pct, 100)
  assert.equal(pool?.tag, null)
  assert.equal(pool?.window, null)
  assert.equal(pool?.five?.pct, 100)
  assert.equal(pool?.week?.pct, 100)
})

test('只有一窗存在且未開始：同樣視為未開始，另一窗為 null', () => {
  const pool = claudeGptPool(null, win(0, null))
  assert.equal(pool?.notStarted, true)
  assert.equal(pool?.five, null)
  assert.equal(pool?.week?.pct, 100)
})

test('一窗未開始、另一窗已開始：瓶頸是已開始的那窗，未開始的那窗照樣保留', () => {
  const pool = claudeGptPool(win(0, null), win(40, at))
  assert.equal(pool?.notStarted, false)
  assert.equal(pool?.tag, '7d')
  assert.equal(pool?.pct, 60)
  assert.equal(pool?.five?.pct, 100)
  assert.equal(pool?.five?.window.resets_at, null)
  assert.equal(pool?.week?.pct, 60)
})

test('5h < 7d：瓶頸為 5h，兩窗的 pct／low／critical 與完整 window 都保留', () => {
  const five = win(80, at, true)
  const week = win(30, at)
  const pool = claudeGptPool(five, week)
  assert.equal(pool?.tag, '5h')
  assert.equal(pool?.pct, 20)
  assert.equal(pool?.window, five)
  assert.deepEqual(pool?.five, { pct: 20, window: five, low: true, critical: false })
  assert.deepEqual(pool?.week, { pct: 70, window: week, low: false, critical: false })
})

test('7d < 5h：瓶頸為 7d，5h 較高時仍完整保留 5h 的 warn／crit', () => {
  const five = win(50, at, true)
  const week = win(96, at, false, true)
  const pool = claudeGptPool(five, week)
  assert.equal(pool?.tag, '7d')
  assert.equal(pool?.pct, 4)
  assert.deepEqual(pool?.five, { pct: 50, window: five, low: true, critical: false })
  assert.deepEqual(pool?.week, { pct: 4, window: week, low: false, critical: true })
})

test('5h == 7d：瓶頸選 5h（重置較快），兩窗剩餘相等', () => {
  const pool = claudeGptPool(win(60, at), win(60, at))
  assert.equal(pool?.tag, '5h')
  assert.equal(pool?.pct, 40)
  assert.equal(pool?.five?.pct, 40)
  assert.equal(pool?.week?.pct, 40)
})

test('單窗撞限 0%：只有那窗、剩餘 0、另一窗為 null', () => {
  const pool = claudeGptPool(win(100, at, true, true), null)
  assert.equal(pool?.tag, '5h')
  assert.equal(pool?.pct, 0)
  assert.equal(pool?.week, null)
})

test('瓶頸與另一窗剩餘相等但只有一窗已開始：選已開始的那窗', () => {
  const pool = claudeGptPool(win(0, null), win(0, at))
  assert.equal(pool?.notStarted, false)
  assert.equal(pool?.tag, '7d')
  assert.equal(pool?.pct, 100)
})
