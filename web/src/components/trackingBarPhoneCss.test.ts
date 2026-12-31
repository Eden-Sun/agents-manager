import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./trackingBar.css', import.meta.url), 'utf8')

test('手機（≤640px）追蹤列收成約 25px：行高 22px、摘要列與收合鈕同高，不裁字', () => {
  const m = css.match(/@media \(max-width: 640px\)\s*\{([\s\S]*?)\n\}/)
  assert.ok(m, '要有 ≤640px 的追蹤列區塊')
  assert.match(m[1], /\.track-line\s*\{\s*min-height:\s*22px;\s*\}/)
  assert.match(m[1], /\.track-summary\s*\{\s*padding:\s*1px 10px;\s*\}/)
  assert.match(m[1], /\.track-collapse\s*\{\s*min-height:\s*22px;\s*\}/)
})

test('追蹤列的 ≤600px 內距與新增的 ≤640px 區塊並存，桌機（>640px）不受影響', () => {
  assert.match(css, /@media \(max-width: 600px\)\s*\{\s*\.track-bar\s*\{\s*padding:\s*2px 8px 0;/)
  assert.doesNotMatch(css, /@media \(min-width: 641px\)[^}]*\.track-line/)
})
