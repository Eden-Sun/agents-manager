import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const css = await readFile(new URL('./quotaStrip.css', import.meta.url), 'utf8')

function ruleBody(selector: string): string {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  const m = css.match(new RegExp(`^\\s*${escaped}\\s*\\{([^}]*)\\}`, 'm'))
  assert.ok(m, `quotaStrip.css 要有 ${selector} 規則`)
  return m[1]
}

test('額度列放不下時水平捲動，格子不被擠壓；有更多格時該側淡出', () => {
  const strip = ruleBody('.main-head .quota-open')
  assert.match(strip, /overflow-x:\s*auto;/)
  assert.match(strip, /flex-wrap:\s*nowrap;/)
  assert.match(strip, /scrollbar-width:\s*none;/)
  assert.match(css, /\.quota-open\[data-fade-right\][^{]*\{[^}]*mask-image:\s*linear-gradient/)
  assert.match(css, /\.quota-open\[data-fade-left\]\[data-fade-right\][^{]*\{[^}]*mask-image:\s*linear-gradient/)
  const cell = ruleBody('.quota-hp')
  assert.match(cell, /flex:\s*none;/)
})

test('整條額度列沒有外框', () => {
  const base = css.match(/(?:^|\n)\.quota-open \{([^}]*)\}/)
  assert.ok(base)
  assert.doesNotMatch(base[1]!, /border|background/)
})

test('沿用讀數的黃點在帳號名左邊、留在自己那格的內距裡，不壓到右邊的窗口標籤', () => {
  const dot = ruleBody('.q-stale-dot')
  const px = (name: string) => Number(dot.match(new RegExp(`\\b${name}:\\s*(-?\\d+)px`))?.[1] ?? NaN)
  assert.doesNotMatch(dot, /\bright:/)
  assert.ok(px('left') >= -3 && px('left') + px('width') <= 1, dot)
})
