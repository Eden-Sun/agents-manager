import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./balanceQuotaChip.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

function rule(selector: string): string {
  const i = css.indexOf(`${selector} {`)
  assert.ok(i >= 0, `balanceQuotaChip.css 要有 ${selector}`)
  return css.slice(i, css.indexOf('}', i))
}

test('費用群組是 2x2 格線：兩欄 max-content、欄距 6px', () => {
  const group = rule('.quota-api-group')
  assert.match(group, /display:\s*grid/)
  assert.match(group, /grid-template-columns:\s*max-content max-content/)
  assert.match(group, /column-gap:\s*6px/)
})

test('只見 1 或 2 個費用時群組收成一欄', () => {
  const block = css.slice(css.indexOf('.quota-api-group[data-count="1"]'))
  const body = block.slice(0, block.indexOf('}'))
  assert.match(body, /grid-template-columns:\s*max-content;/)
  assert.doesNotMatch(body, /max-content max-content/)
})

test('格子是單行（圖示＋金額）、無邊框', () => {
  const cell = rule('.quota-api-group .quota-balance')
  assert.match(cell, /flex-direction:\s*row/)
  assert.match(cell, /border:\s*0;/)
})

test('已自動停止的 Muse 格子用虛線框標出可點', () => {
  const gopaid = rule('.quota-api-group .quota-balance.muse-gopaid')
  assert.match(gopaid, /border:\s*1px dashed/)
})

test('舊的 Muse 兩行 chip 樣式已移除', () => {
  assert.doesNotMatch(css, /\.quota-balance\.muse-chip/)
  assert.doesNotMatch(css, /\.muse-chip-lines/)
})
