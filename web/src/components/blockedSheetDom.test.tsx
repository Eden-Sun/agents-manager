import test, { before, after, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, TerminalSnapshot } from '../api/types'
import { readFileSync } from 'node:fs'
import { join } from 'node:path'
import { BlockedModal } from './BlockedModal'

before(setupDom)
afterEach(async () => { await unmountAll(); resetStoreForTest() })
after(teardownDom)

const MENU = ['問題？', '', '❯ 1. 甲', '  2. 乙', '', 'Enter to select · ↑/↓ to navigate · Esc to cancel'].join('\n')

async function open(text = MENU) {
  let deliver!: (snap: TerminalSnapshot) => void
  useStore.setState({
    selectedBotId: 'b1', bots: [{ id: 'b1', kind: 'claude' } as Bot],
    readTerminal: () => new Promise((resolve) => { deliver = resolve }),
  })
  await mount(<BlockedModal botId="b1" onClose={() => {}} />)
  await act(async () => { deliver({ text, columns: 120, rows: 40, revision: 1 } as TerminalSnapshot) })
  return document.querySelector('.blocked-modal') as HTMLElement
}

test('選單模式帶 is-menu（手機才會成底部 sheet），沒有終端原文', async () => {
  const modal = await open()
  assert.equal(modal.classList.contains('is-menu'), true)
  assert.equal(modal.querySelector('pre.blocked-modal-term'), null)
})

test('展開終端原文後不帶 is-menu（手機維持全螢幕）', async () => {
  const modal = await open()
  await act(async () => { (modal.querySelector('.bc-more') as HTMLButtonElement).click() })
  assert.ok(modal.querySelector('pre.blocked-modal-term'))
  assert.equal(modal.classList.contains('is-menu'), false)
})

test('防誤刪確認框帶 is-confirm（手機把 Yes／No 固定在底部），一般選單不帶；兩個選項都畫出來', async () => {
  assert.equal((await open()).classList.contains('is-confirm'), false)
  for (const name of ['claude-2.1.358-unverified-rm.txt', 'claude-2.1.358-rm-not-ruled-out.txt', 'claude-2.1.358-rmdir.txt', 'claude-2.1.358-shell-c-unchecked.txt']) {
    const screen = readFileSync(join(import.meta.dirname, '../lib/__fixtures__', name), 'utf8')
    for (const text of [screen, screen.replace(/Dangerous rm operation not ruled out .*/, 'Checking this command took too long, and it may remove files. This requires explicit approval.')]) {
      await unmountAll()
      const modal = await open(text)
      assert.equal(modal.classList.contains('is-confirm'), true)
      assert.deepEqual([...modal.querySelectorAll('.bc-list .bc-title')].map((e) => e.textContent), ['Yes', 'No'])
      assert.equal((modal.querySelector('.blocked-modal-hints input') as HTMLInputElement).disabled, true)
    }
  }
  const css = readFileSync(join(import.meta.dirname, 'blockedChoices.css'), 'utf8')
  assert.match(css, /\.is-confirm \.blocked-modal-body \.bc-list \{\s*position: sticky;\s*bottom:/)
})

test('窄終端的長警語：警語與指令都完整，鍵盤直通鎖住', async () => {
  for (const cols of ['', '-50cols', '-40cols', '-34cols']) {
    await unmountAll()
    const modal = await open(readFileSync(join(import.meta.dirname, `../lib/__fixtures__/claude-2.1.358-rm-long-warning${cols}.txt`), 'utf8'))
    assert.equal(modal.classList.contains('is-confirm'), true, cols)
    assert.match(modal.querySelector('.bc-cmd')?.textContent ?? '', /^\s*rm -f "\$\{S:\?\}"/, cols)
    assert.match(modal.querySelector('.bc-ctx-warn')?.textContent ?? '', /Dangerous rm operation on/, cols)
    assert.equal((modal.querySelector('.blocked-modal-hints input') as HTMLInputElement).disabled, true, cols)
  }
})
