import test from 'node:test'
import assert from 'node:assert/strict'
import { contextFigures, contextText, contextWindowTitle, tokenCountLabel } from './contextSize.ts'

test('token 數統一單位：1000k 以下寫 k（四捨五入），999.5k 起寫 1.0M，小於 1000 寫原數', () => {
  assert.equal(tokenCountLabel(812), '812')
  assert.equal(tokenCountLabel(9_800), '10k')
  assert.equal(tokenCountLabel(281_500), '282k')
  assert.equal(tokenCountLabel(321_000), '321k')
  assert.equal(tokenCountLabel(98_000), '98k')
  assert.equal(tokenCountLabel(999_499), '999k')
  assert.equal(tokenCountLabel(999_500), '1.0M')
  assert.equal(tokenCountLabel(1_000_000), '1.0M')
  assert.equal(tokenCountLabel(1_500_000), '1.5M')
  assert.equal(tokenCountLabel(9_960_000), '10.0M')
  assert.equal(tokenCountLabel(9_950_000), '10.0M')
})

test('真實 token 數優先；只有百分比加視窗大小時用 pct×視窗估算 token；都沒有就不編', () => {
  assert.deepEqual(contextFigures({ tokens: 280_000, pct: 28, size: 1_000_000 }), { tokens: 280_000, pct: 28 })
  assert.deepEqual(contextFigures({ tokens: null, pct: 28, size: 1_000_000 }), { tokens: 280_000, pct: 28 })
  assert.deepEqual(contextFigures({ tokens: 280_000, pct: null, size: 1_000_000 }), { tokens: 280_000, pct: 28 })
  assert.deepEqual(contextFigures({ tokens: null, pct: 7, size: null }), { tokens: null, pct: 7 })
  assert.deepEqual(contextFigures({ tokens: null, pct: null, size: 1_000_000 }), { tokens: null, pct: null })
  assert.deepEqual(contextFigures({ tokens: 0, pct: null, size: 200_000 }), { tokens: null, pct: null })
})

test('context 文字：k 為主、百分比在後；視窗未知只寫百分比；只有 token 只寫 k；都沒有回 null', () => {
  assert.equal(contextText({ tokens: 280_000, pct: 28 }), '280k · 28%')
  assert.equal(contextText({ tokens: 280_000, pct: 28.4 }), '280k · 28%')
  assert.equal(contextText({ tokens: null, pct: 7 }), '7%')
  assert.equal(contextText({ tokens: 12_000, pct: null }), '12k')
  assert.equal(contextText({ tokens: null, pct: null }), null)
})

test('窄螢幕模式丟掉百分比，只留 k 數；沒有 k 數時仍寫百分比', () => {
  assert.equal(contextText({ tokens: 280_000, pct: 28 }, { narrow: true }), '280k')
  assert.equal(contextText({ tokens: null, pct: 7 }, { narrow: true }), '7%')
  assert.equal(contextText({ tokens: null, pct: null }, { narrow: true }), null)
})

test('提示用的完整視窗：已用 / 視窗，沒有視窗只寫已用', () => {
  assert.equal(contextWindowTitle({ tokens: 280_000, pct: 28 }, 1_000_000), '280k / 1.0M')
  assert.equal(contextWindowTitle({ tokens: 280_000, pct: 28 }, null), '280k')
  assert.equal(contextWindowTitle({ tokens: null, pct: 28 }, 1_000_000), null)
})
