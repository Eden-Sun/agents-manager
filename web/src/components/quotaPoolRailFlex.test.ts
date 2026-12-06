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

test('頂部展開時 agy 的 C 條（pool rail）跟 5h／7d 量表一樣隨容器伸展', () => {
  const wrap = ruleBody('.main-head .quota-bar-wrap')
  const rail = ruleBody('.main-head .quota-pool-rail')
  assert.match(rail, /flex:\s*1 1 38px;/)
  assert.match(rail, /width:\s*auto;/)
  assert.match(rail, /min-width:\s*38px;/)
  assert.match(rail, /max-width:\s*none;/)
  assert.equal(
    rail.replace(/\s+/g, ' ').trim(),
    wrap.replace(/\s+/g, ' ').trim(),
    'pool rail 的伸展規則要跟 quota-bar-wrap 一致',
  )
})

test('收合列的 C 條跟量表同為 24px 下限、可伸展', () => {
  const wrap = ruleBody('.main-head .quota-open.collapsed .quota-bar-wrap')
  const rail = ruleBody('.main-head .quota-open.collapsed .quota-pool-rail')
  assert.match(rail, /flex:\s*1 0 24px;/)
  assert.match(rail, /min-width:\s*24px;/)
  assert.equal(
    rail.replace(/\s+/g, ' ').trim(),
    wrap.replace(/\s+/g, ' ').trim(),
    'collapsed pool rail 要跟 collapsed quota-bar-wrap 一致',
  )
})

test('quota-pool-rail 的固定 38px 寬只留在基底規則，展開規則都會覆寫它', () => {
  const base = ruleBody('.quota-pool-rail')
  assert.match(base, /width:\s*38px;/)
  const mainHead = css.indexOf('.main-head .quota-pool-rail {')
  assert.ok(mainHead > css.indexOf('.quota-pool-rail {'), '展開規則要排在基底規則之後')
})
