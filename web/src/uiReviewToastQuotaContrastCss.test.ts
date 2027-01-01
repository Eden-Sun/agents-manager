import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const read = (p: string) => readFileSync(new URL(p, import.meta.url), 'utf8')
const styles = read('./styles.css')
const quota = read('./components/quotaStrip.css')
const picker = read('./components/modelPicker.css')

test('桌機 toast 貼在輸入列上方、左緣對齊對話欄，不壓 sidebar 底部按鈕', () => {
  const m = styles.match(/(?:^|\n)\.notices\s*\{([^}]*)\}/)
  assert.ok(m)
  assert.match(m[1], /bottom:\s*calc\(var\(--composer-chrome-h, var\(--composer-bottom-offset, 76px\)\)\s*\+\s*var\(--composer-bottom-gap, 0px\)\s*\+\s*12px\)/)
  assert.match(m[1], /left:\s*calc\(var\(--composer-left, var\(--sidebar-col\)\)\s*\+\s*12px\)/)
  assert.doesNotMatch(m[1], /(?:^|\s)(?:top|right):/)
})

test('額度 stale 標記是標籤左側的小點，不疊到進度條，保留 tooltip 文字', () => {
  const m = quota.match(/\.quota-window-stale\s*\{([^}]*)\}/)
  assert.ok(m)
  assert.match(m[1], /position:\s*absolute/)
  assert.match(m[1], /left:\s*-5px/)
  assert.match(m[1], /font-size:\s*0/)
  assert.match(quota, /\.q-win:has\(> \.quota-window-stale\)\s*\{\s*position:\s*relative/)
})

test('active 模型鈕裡的副標用 --accent-text，不沿用深灰的 field-note 色', () => {
  assert.match(picker, /\.opt-group \.opt\.on \.field-note\s*\{\s*color:\s*var\(--accent-text\);?\s*\}/)
})
