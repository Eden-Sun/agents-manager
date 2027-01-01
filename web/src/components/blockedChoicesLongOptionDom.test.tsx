import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest } from '../store/store'
import { BlockedChoices } from './BlockedChoices'
import { keysToSelect, parseChoiceMenu } from '../lib/tuiChoices'

before(setupDom)
afterEach(async () => { await unmountAll(); resetStoreForTest() })
after(teardownDom)

const screen = (name: string) =>
  readFileSync(new URL(`./testdata/claude-2.1.358-call-${name}-question.txt`, import.meta.url), 'utf8')

for (const [name, at, label] of [
  ['bash', 2, 'Yes, and switch to auto mode · auto mode handles these prompts for you'],
  ['edit', 1, 'Yes, and switch to accept edits (auto-approve file edits and common file commands) for this session (shift+tab)'],
] as const) {
  test(`通話中的權限問題（${name}）：會換模式的選項帶 CLI 原文，被截斷時有展開箭頭`, async () => {
    const menu = parseChoiceMenu(screen(name))!
    assert.equal(menu.choices[at].title, label)
    assert.deepEqual(keysToSelect(menu, at), [...Array(at).fill('down'), 'enter'])
    const own = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'scrollWidth')
    const ownClientWidth = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'clientWidth')!
    Object.defineProperty(HTMLElement.prototype, 'scrollWidth', {
      configurable: true,
      get(this: HTMLElement) { return this.classList.contains('bc-title') ? (this.textContent ?? '').length * 8 : 0 },
    })
    Object.defineProperty(HTMLElement.prototype, 'clientWidth', { configurable: true, get: () => 211 })
    try {
      const root = await mount(<BlockedChoices botId="b1" menu={menu} />)
      const rows = [...root.querySelectorAll<HTMLElement>('.bc-row')]
      assert.equal(rows[at].dataset.wide, '1')
      assert.equal(rows[0].dataset.wide, undefined)
      await click(rows[at].querySelector<HTMLButtonElement>('.bc-chev')!)
      assert.ok(rows[at].querySelector('.bc-open'))
      assert.equal(rows[at].querySelector('.bc-title')?.textContent, label)
    } finally {
      if (own) Object.defineProperty(HTMLElement.prototype, 'scrollWidth', own)
      else delete (HTMLElement.prototype as unknown as Record<string, unknown>).scrollWidth
      Object.defineProperty(HTMLElement.prototype, 'clientWidth', ownClientWidth)
    }
  })
}
