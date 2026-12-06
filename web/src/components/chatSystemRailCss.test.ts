import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const chat = await readFile(new URL('./chatPanel.css', import.meta.url), 'utf8')
const styles = await readFile(new URL('../styles.css', import.meta.url), 'utf8')

function ruleBody(src: string, selector: string): string {
  const i = src.indexOf(`${selector} {`)
  assert.ok(i >= 0, `找不到規則 ${selector}`)
  return src.slice(i, src.indexOf('}', i))
}

test('rail 左邊框與左下小圓角只套在 assistant 氣泡，不汙染使用者與系統氣泡', () => {
  assert.doesNotMatch(styles, /\.msg\.rail \.bubble\.rail/)
  assert.doesNotMatch(styles, /(^|\}|,)\s*\.bubble\.rail\s*[,{]/m)
  const body = ruleBody(styles, '.msg.assistant .bubble.rail')
  assert.match(body, /border-left:\s*3px solid/)
  assert.match(body, /border-bottom-left-radius:\s*4px;/)
})

test('系統膠囊維持完整 999px 圓角，且沒有 rail 的左邊框', () => {
  const pill = ruleBody(styles, '.msg.system .bubble')
  assert.match(pill, /border-radius:\s*999px;/)
  assert.doesNotMatch(styles, /\.msg\.system \.bubble\.rail\s*\{[^}]*border-left/)
})

test('系統通知的 meta 列（標籤）置中，不靠左', () => {
  const body = ruleBody(chat, '.msg.system .msg-meta-above')
  assert.match(body, /justify-content:\s*center;/)
})
