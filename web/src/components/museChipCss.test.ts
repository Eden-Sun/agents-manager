import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./balanceQuotaChip.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

function rule(selector: string): string {
  const i = css.indexOf(`${selector} {`)
  assert.ok(i >= 0, `balanceQuotaChip.css 要有 ${selector}`)
  return css.slice(i, css.indexOf('}', i))
}

test('費用群組無框一欄：沒有邊框與底色，整群可點', () => {
  const group = rule('.quota-api-group')
  assert.match(group, /flex-direction:\s*column/)
  assert.match(group, /border:\s*0;/)
  assert.match(group, /background:\s*none/)
  assert.match(group, /cursor:\s*pointer/)
  assert.doesNotMatch(group, /position:\s*(absolute|fixed)/)
})

test('格子每列 11px、字 10px、圖示 10px，金額靠右', () => {
  const cell = rule('.quota-api-group .quota-balance')
  assert.match(cell, /height:\s*11px/)
  assert.match(cell, /line-height:\s*11px/)
  assert.match(cell, /font-size:\s*10px/)
  assert.match(cell, /justify-content:\s*space-between/)
  assert.match(cell, /border:\s*0;/)
  const glyph = rule('.quota-api-group .quota-balance .kind-glyph')
  assert.match(glyph, /font-size:\s*10px/)
})

test('2x2 格線只在桌機，沒有 Muse 虛線框樣式', () => {
  const gridRules = [...css.matchAll(/([^{}]+)\{[^{}]*(?:grid-template-columns|font-size:\s*11px|height:\s*14px)[^{}]*\}/g)]
  assert.ok(gridRules.length >= 3)
  for (const [, selectors] of gridRules) {
    for (const selector of selectors.split(',')) assert.match(selector, /\.quota-open\[data-desktop\] ~ \.quota-api-group\[data-count='[34]'\]/)
  }
  assert.doesNotMatch(css, /\.muse-gopaid/)
  assert.doesNotMatch(css, /dashed/)
})

test('警告色落在金額上；已自動停止的 Muse 金額用強調色', () => {
  const warn = rule('.quota-api-group .quota-balance.warn .quota-balance-v')
  assert.match(warn, /color:\s*var\(--warn/)
  const stopped = rule('.quota-api-group .quota-balance.muse-stopped .quota-balance-v')
  assert.match(stopped, /color:\s*var\(--accent-ink\)/)
})

test('明細 sheet 的列至少 44px 高', () => {
  const row = rule('.quota-api-sheet .quota-pop-balance')
  assert.match(row, /min-height:\s*44px/)
})
