import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const css = (await readFile(new URL('./memPopover.css', import.meta.url), 'utf8')).replace(/\/\*[\s\S]*?\*\//g, '')

function phoneBlocks(): string {
  const out: string[] = []
  const re = /@media \(width <= 640px\) \{/g
  for (let m = re.exec(css); m; m = re.exec(css)) {
    let depth = 1
    let i = m.index + m[0].length
    for (; i < css.length && depth > 0; i++) {
      if (css[i] === '{') depth++
      else if (css[i] === '}') depth--
    }
    out.push(css.slice(m.index + m[0].length, i - 1))
  }
  return out.join('\n')
}

function rule(src: string, selector: string): string {
  const m = new RegExp(`(?:^|\\n)\\s*${selector.replace('.', '\\.')}\\s*\\{([^}]*)\\}`).exec(src)
  return m?.[1] ?? ''
}

test('手機寬度：記憶體 popover 的表格不比 popover 寬，停止鈕那一欄不被擠到水平捲動區外', () => {
  const phone = phoneBlocks()
  const argv = rule(phone, '.mem-pop-argv')
  assert.match(argv, /\bwidth:\s*100%/, '程式欄吃掉剩餘寬度')
  assert.match(argv, /\bmax-width:\s*0\b/, '程式欄可縮到比內容窄，以省略號截斷')
  const owner = Number(/\bmax-width:\s*(\d+)px/.exec(rule(phone, '.mem-pop-owner'))?.[1] ?? Infinity)
  assert.ok(owner <= 96, `誰的欄在手機要收窄（目前 ${owner}px）`)
})

test('桌面的欄寬不變：程式欄 240px、誰的欄 130px 仍是基礎規則', () => {
  assert.match(rule(css.replace(phoneBlocks(), ''), '.mem-pop-argv'), /max-width:\s*240px/)
  assert.match(rule(css.replace(phoneBlocks(), ''), '.mem-pop-owner'), /max-width:\s*130px/)
})
