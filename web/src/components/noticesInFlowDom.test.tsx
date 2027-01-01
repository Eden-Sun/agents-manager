import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Project } from '../api/types'
import { PHONE_QUERY } from '../hooks/useMediaQuery'
import { Notices } from '../App'
import { ChatPanel } from './ChatPanel'

const css = await readFile(new URL('../styles.css', import.meta.url), 'utf8')

before(setupDom)
afterEach(unmountAll)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

async function mountChat() {
  mockApi(sharedMock)
  resetStoreForTest()
  useStore.setState({
    bots: [{ id: 'b1', name: 'alpha', project_id: 'p1', kind: 'claude' } as Bot],
    projects: [{ id: 'p1', name: 'p', path: '/p', host: 'local' } as unknown as Project],
    selectedBotId: 'b1',
    notices: [],
  } as never)
  await mount(
    <>
      <ChatPanel onOpenSidebar={() => {}} />
      <Notices />
    </>,
  )
  await until(() => document.querySelector('.chat .chat-dock') !== null, '對話欄畫出來')
  await act(async () => useStore.getState().notify('info', 'alpha 已重新啟動'))
  await until(() => document.querySelector('.notice') !== null, '通知出現')
}

test('桌機：通知排在對話欄裡、訊息列之後輸入區之前，不蓋在訊息上', async () => {
  await mountChat()
  const stack = document.querySelector<HTMLElement>('.notices')!
  const slot = stack.parentElement!
  assert.equal(slot.className, 'notices-slot')
  assert.equal(slot.parentElement!.classList.contains('chat'), true)
  const order = [...slot.parentElement!.children]
  assert.ok(order.indexOf(document.querySelector('.chat > .msg-list-wrap')!) < order.indexOf(slot))
  assert.ok(order.indexOf(slot) < order.indexOf(document.querySelector('.chat > .chat-dock')!))
  assert.equal(stack.getAttribute('aria-live'), 'polite')
  const inFlow = /@media \(width >= 641px\) \{\s*\.notices-slot > \.notices \{([^}]*)\}/.exec(css)![1]!
  assert.match(inFlow, /position: static;/)
  assert.doesNotMatch(inFlow, /position: (fixed|absolute)/)
  assert.match(css, /body:has\(\.modal-backdrop, \.confirm-backdrop, \.bot-settings\) \.notices-slot > \.notices \{\s*position: fixed;/)
})

test('手機：通知維持原本的浮動位置，不搬進對話欄', async () => {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q === PHONE_QUERY, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    await mountChat()
    assert.equal(document.querySelector('.notices')!.closest('.chat'), null)
  } finally {
    window.matchMedia = original
  }
})
