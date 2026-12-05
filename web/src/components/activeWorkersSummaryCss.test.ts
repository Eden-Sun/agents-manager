import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./activeWorkers.css', import.meta.url), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '')

function ruleBody(selector: string): string {
  const i = css.indexOf(`${selector} {`)
  assert.ok(i >= 0, `activeWorkers.css 找不到 ${selector}`)
  return css.slice(i, css.indexOf('}', i))
}

test('摘要列是整列寬的按鈕：整條都能點、點了收合，hover 有淡底色提示', () => {
  const summary = ruleBody('.aw-summary')
  assert.match(summary, /width:\s*100%/)
  assert.match(summary, /box-sizing:\s*border-box/)
  assert.match(summary, /text-align:\s*left/)
  assert.match(summary, /cursor:\s*pointer/)
  const hover = ruleBody('.aw-summary:hover')
  assert.match(hover, /background:\s*\S/)
})
