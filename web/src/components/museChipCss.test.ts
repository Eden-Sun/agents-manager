import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./balanceQuotaChip.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

function rule(selector: string): string {
  const i = css.indexOf(`${selector} {`)
  assert.ok(i >= 0, `balanceQuotaChip.css 要有 ${selector}`)
  return css.slice(i, css.indexOf('}', i))
}

test('Muse 圖示與兩行文字並排（row），不會疊在文字上方或中間', () => {
  const chip = rule('.quota-balance.muse-chip')
  assert.match(chip, /flex-direction:\s*row/)
  assert.match(chip, /min-width:\s*max-content/)
})

test('Muse 圖示是固定 1em 方塊、不絕對定位、不收縮', () => {
  const glyph = rule('.quota-balance.muse-chip .kind-glyph')
  assert.match(glyph, /flex:\s*none/)
  assert.match(glyph, /width:\s*1em/)
  assert.match(glyph, /height:\s*1em/)
  assert.doesNotMatch(css, /\.muse-chip[^{]*\{[^}]*position:\s*absolute/)
})

test('狀態行與金額各自一行、不換行、不被裁切', () => {
  const lines = rule('.muse-chip-lines')
  assert.match(lines, /white-space:\s*nowrap/)
  assert.match(lines, /align-items:\s*flex-start/)
  const line = rule('.muse-chip-lines > span')
  assert.match(line, /display:\s*block/)
  assert.match(line, /white-space:\s*nowrap/)
})
