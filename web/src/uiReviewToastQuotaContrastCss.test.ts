import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const read = (p: string) => readFileSync(new URL(p, import.meta.url), 'utf8')
const styles = read('./styles.css')
const quota = read('./components/quotaStrip.css')
const picker = read('./components/modelPicker.css')

test('桌機 toast 固定在右上角標題列下方，不壓輸入列與最新訊息', () => {
  const m = styles.match(/(?:^|\n)\.notices\s*\{([^}]*)\}/)
  assert.ok(m)
  assert.match(m[1], /top:\s*calc\(env\(safe-area-inset-top\)\s*\+\s*64px\)/)
  assert.match(m[1], /right:\s*16px/)
  assert.doesNotMatch(m[1], /bottom:/)
})

test('額度 stale 標記是標籤左側的小點，不疊到進度條，保留 tooltip 文字', () => {
  const m = quota.match(/\.quota-window-stale\s*\{([^}]*)\}/)
  assert.ok(m)
  assert.match(m[1], /position:\s*absolute/)
  assert.match(m[1], /left:\s*-5px/)
  assert.match(m[1], /font-size:\s*0/)
  assert.match(quota, /\.quota-window-name:has\(> \.quota-window-stale\)\s*\{\s*position:\s*relative/)
})

test('active 模型鈕裡的副標用 --accent-text，不沿用深灰的 field-note 色', () => {
  assert.match(picker, /\.opt-group \.opt\.on \.field-note\s*\{\s*color:\s*var\(--accent-text\);?\s*\}/)
})
