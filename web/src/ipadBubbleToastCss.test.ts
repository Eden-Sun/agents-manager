import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const css = readFileSync(new URL('./styles.css', import.meta.url), 'utf8')
const previewCss = readFileSync(new URL('./components/previewColumn.css', import.meta.url), 'utf8')
const mobileCss = readFileSync(new URL('./components/mobilePreview.css', import.meta.url), 'utf8')

test('Markdown 載入前的純文字 fallback 在 .bubble.md 內仍會折行，不被 pre 的 white-space: pre 蓋掉', () => {
  const m = css.match(/\.bubble \.md-plain,\s*\.bubble\.md pre\.md-plain\s*\{([^}]*)\}/)
  assert.ok(m, '.bubble.md pre.md-plain 要有比 .bubble.md pre 更高的 specificity')
  assert.match(m[1], /white-space:\s*pre-wrap/)
  assert.match(m[1], /overflow-wrap:\s*anywhere/)
  assert.match(m[1], /background:\s*transparent/)
})

test('氣泡內 pre 與表格限制在氣泡寬度內並可水平捲動', () => {
  assert.match(css, /\.bubble\.md pre\s*\{[^}]*max-width:\s*100%[^}]*overflow-x:\s*auto/)
  assert.match(css, /\.bubble\.md \.md-table-wrap\s*\{[^}]*max-width:\s*100%[^}]*overflow-x:\s*auto/)
  assert.match(css, /\.bubble\.md th, \.bubble\.md td\s*\{[^}]*min-width:\s*4em/)
  assert.match(css, /\.bubble\.md th\s*\{\s*white-space:\s*nowrap/)
  assert.match(css, /\.bubble\.md p,\s*\.bubble\.md li,\s*\.bubble\.md a\s*\{\s*overflow-wrap:\s*anywhere/)
})

test('平板與桌機 toast 都在左下角，不再放回右上角；modal 開啟時仍讓到左下角', () => {
  assert.doesNotMatch(css, /@media \(641px <= width <= 1366px\)\s*\{\s*\.notices/)
  assert.match(css, /@media \(width >= 641px\)\s*\{\s*body:has\(\.modal-backdrop, \.confirm-backdrop\) \.notices\s*\{[^}]*top:\s*auto[^}]*right:\s*auto[^}]*bottom:[^}]*left:/)
  assert.match(css, /\.notice\.leaving\s*\{[^}]*animation:\s*notice-out/)
})

test('641–1024px（側欄收起）toast 墊在 composer 上方、左緣貼對話欄（收起時為 0），不壓多行輸入框；手機 CSS 不變', () => {
  assert.match(css, /@media \(641px <= width <= 1024px\)\s*\{\s*\.notices\s*\{\s*bottom:\s*calc\(var\(--composer-chrome-h, var\(--composer-bottom-offset, 76px\)\)\s*\+\s*var\(--composer-bottom-gap, 0px\)\s*\+\s*12px\);\s*left:\s*calc\(var\(--composer-left, 0px\)\s*\+\s*12px\)/)
  assert.match(css, /@media \(width <= 640px\)\s*\{\s*\.notices\s*\{\s*top:\s*auto;\s*right:\s*12px;\s*bottom:\s*calc\(var\(--composer-bottom-offset, 76px\)\s*\+\s*env\(safe-area-inset-bottom\)\)/)
})

test('側欄寬度只在 --sidebar-col 定義一次，預覽欄格線與 notices 後備都讀同一個變數', () => {
  assert.match(css, /\.app \{\s*--sidebar-col: clamp\(288px, 18vw, 344px\);\s*display: grid;\s*grid-template-columns: var\(--sidebar-col\) minmax\(0, 1fr\) auto;/)
  assert.match(css, /@media \(width > 1024px\) and \(width <= 1366px\) \{\s*\.app \{\s*--sidebar-col: clamp\(248px, 21vw, 280px\);\s*\}\s*\}/)
  assert.doesNotMatch(previewCss, /clamp\(288px, 18vw, 344px\)/)
  assert.doesNotMatch(mobileCss, /clamp\(288px, 18vw, 344px\)/)
  assert.doesNotMatch(css, /grid-template-columns: clamp\(248px/)
  assert.match(previewCss, /body:has\(\.preview-col:not\(\.rail\)\) \.app \{\s*grid-template-columns: var\(--sidebar-col\) minmax\(360px, 1fr\) auto auto;/)
})
