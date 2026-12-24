import test, { before, after, afterEach } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, keydown, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, TerminalSnapshot } from '../api/types'
import { BlockedModal } from './BlockedModal'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStoreForTest()
  document.getElementById('behind')?.remove()
})
after(teardownDom)

const SCREEN = ['要繼續嗎？', '', '按 y 繼續'].join('\n')

async function open(phone = false) {
  const origMatch = window.matchMedia
  window.matchMedia = ((q: string) => ({
    matches: phone && q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {},
  })) as unknown as typeof window.matchMedia
  const behind = document.createElement('textarea')
  behind.id = 'behind'
  document.body.append(behind)
  const sent: string[][] = []
  let closed = 0
  useStore.setState({
    selectedBotId: 'b1', bots: [{ id: 'b1', kind: 'claude', name: 'agent' } as Bot],
    readTerminal: async () => ({ text: SCREEN, columns: 120, rows: 40, revision: 1 }) as TerminalSnapshot,
    sendKeys: async (_id: string, keys: string[]) => { sent.push(keys) },
  } as never)
  await mount(<BlockedModal botId="b1" onClose={() => { closed++ }} />)
  await settle(30)
  const modal = document.querySelector('.blocked-modal') as HTMLElement
  return { modal, behind, sent, closed: () => closed, restore: () => { window.matchMedia = origMatch } }
}

test('desktop: not a modal, a click outside does not close and the page behind keeps focus', async () => {
  const h = await open()
  try {
    assert.equal(h.modal.getAttribute('role'), 'dialog')
    assert.equal(h.modal.hasAttribute('aria-modal'), false)
    assert.ok(h.modal.getAttribute('aria-label'))
    const backdrop = h.modal.parentElement!
    assert.equal(backdrop.classList.contains('blocked-backdrop'), true)
    assert.equal(document.activeElement, h.modal.querySelector('pre.blocked-modal-term'))
    await click(backdrop)
    assert.equal(h.closed(), 0)
    assert.equal(h.behind.closest('[inert]'), null)
    assert.equal(h.behind.closest('[aria-hidden="true"]'), null)
    await act(async () => { h.behind.focus() })
    await settle(30)
    assert.equal(document.activeElement, h.behind)
    const tab = await keydown(h.behind, 'Tab')
    assert.equal(tab.defaultPrevented, false)
  } finally { h.restore() }
})

test('desktop: Esc and passthrough keys act only while focus is inside the dialog', async () => {
  const h = await open()
  try {
    await act(async () => { h.behind.focus() })
    await keydown(h.behind, 'Escape')
    assert.equal(h.closed(), 0)
    await act(async () => { (h.modal.querySelector('.blocked-modal-hints input') as HTMLInputElement).click() })
    const outside = await keydown(h.behind, '1')
    assert.equal(outside.defaultPrevented, false)
    assert.deepEqual(h.sent, [])
    const term = h.modal.querySelector('pre.blocked-modal-term') as HTMLElement
    const inside = await keydown(term, '1')
    assert.equal(inside.defaultPrevented, true)
    assert.deepEqual(h.sent, [['1']])
    await act(async () => { (h.modal.querySelector('.blocked-modal-hints input') as HTMLInputElement).click() })
    await keydown(term, 'Escape')
    assert.equal(h.closed(), 1)
    await click(h.modal.querySelector('.modal-head .icon-btn')!)
    assert.equal(h.closed(), 2)
  } finally { h.restore() }
})

test('phone: still a modal sheet, a tap on the backdrop closes and focus is pulled back', async () => {
  const h = await open(true)
  try {
    assert.equal(h.modal.getAttribute('aria-modal'), 'true')
    await act(async () => { h.behind.focus() })
    await settle(30)
    assert.equal(h.modal.contains(document.activeElement), true)
    await click(h.modal.parentElement!)
    assert.equal(h.closed(), 1)
  } finally { h.restore() }
})
