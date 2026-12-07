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

test('雙膠囊：兩半與填色各自是完整膠囊，避免同色時黏成一塊', () => {
  assert.match(ruleBody('.quota-pool-half'), /border-radius:\s*999px;/)
  assert.match(ruleBody('.quota-pool-fill'), /border-radius:\s*999px;/)
  assert.doesNotMatch(css, /\.quota-pool-half\.(five|week)\s*\{[^}]*border-radius/)
  assert.doesNotMatch(css, /\.quota-pool-half\.(five|week)\s+\.quota-pool-fill\s*\{[^}]*border-radius/)
})

test('雙膠囊：桌面 popover 縫 1.5px、側欄緊湊縫 1px，高度含縫', () => {
  const rail = ruleBody('.quota-pool-rail')
  assert.match(rail, /--pool-gap:\s*1\.5px;/)
  assert.match(rail, /gap:\s*var\(--pool-gap\);/)
  assert.match(rail, /height:\s*calc\(var\(--half\)\s*\*\s*2\s*\+\s*var\(--pool-gap\)\);/)
  assert.match(ruleBody('.quota-pool-rail.sm'), /--pool-gap:\s*1px;/)
})

test('雙膠囊：手機（≤640px）縫再小一點，popover 1px、側欄 0.75px', () => {
  const media = css.match(/@media \(width <= 640px\) \{([\s\S]*?)\n\}/g) ?? []
  const phone = media.find((m) => m.includes('.quota-pop .quota-pool-rail'))
  assert.ok(phone, '手機媒體查詢要有 .quota-pop .quota-pool-rail')
  assert.match(phone, /\.quota-pop \.quota-pool-rail\s*\{\s*--pool-gap:\s*1px;/)
  assert.match(phone, /\.quota-pool-rail\.sm\s*\{\s*--pool-gap:\s*0\.75px;/)
  assert.ok(css.indexOf('.quota-pool-rail.sm {') < css.indexOf(phone), '手機規則排在側欄基底規則之後才會覆寫')
})

test('marked 偽元素只在對應那一半產生內容，另一半不多出一顆圓點', () => {
  assert.doesNotMatch(css, /\.quota-pool-half\.marked::before,\s*\.quota-pool-half\.marked::after\s*\{[^}]*content/)
  assert.match(ruleBody('.quota-pool-half.five.marked::before'), /content:\s*''/)
  assert.match(ruleBody('.quota-pool-half.week.marked::after'), /content:\s*''/)
})
