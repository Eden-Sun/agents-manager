import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import type { Bot, Project } from '../api/types'
import { PHONE_QUERY } from '../hooks/useMediaQuery'
import { announceStaleBundle, resetStaleBundleForTest } from '../lib/staleBundle'
import { Notices } from '../App'
import { ChatPanel } from './ChatPanel'

const css = await readFile(new URL('../styles.css', import.meta.url), 'utf8')

before(setupDom)
afterEach(async () => {
  await unmountAll()
  resetStaleBundleForTest()
})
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
  const slot = stack.closest('.notices-slot')!
  assert.equal(slot.className, 'notices-slot')
  assert.equal(slot.parentElement!.classList.contains('chat'), true)
  const order = [...slot.parentElement!.children]
  assert.ok(order.indexOf(document.querySelector('.chat > .msg-list-wrap')!) < order.indexOf(slot))
  assert.ok(order.indexOf(slot) < order.indexOf(document.querySelector('.chat > .chat-dock')!))
  assert.equal(stack.getAttribute('aria-live'), 'polite')
  const inFlow = /@media \(width >= 641px\) \{\s*\.notices-slot \.notices \{([^}]*)\}/.exec(css)![1]!
  assert.match(inFlow, /position: static;/)
  assert.doesNotMatch(inFlow, /position: (fixed|absolute)/)
  assert.match(css, /body:has\(\.modal-backdrop, \.confirm-backdrop, \.bot-settings\) \.notices-slot \.notices \{\s*position: fixed;/)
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

const over = (el: Element, type: 'pointerover' | 'pointerout') =>
  act(() => {
    el.dispatchEvent(new PointerEvent(type, { bubbles: true, pointerType: 'mouse' }))
  })

test('滑鼠停在通知上時切到終端分頁：暫停解除，之後的通知照樣 6 秒收掉', { timeout: 30_000 }, async () => {
  await mountChat()
  await over(document.querySelector('.notice')!, 'pointerover')
  await act(async () => useStore.getState().setRightTab('terminal'))
  await until(() => document.querySelector('.notices-slot') === null && document.querySelector('.notices') !== null, '通知搬出對話欄')
  await act(async () => useStore.getState().notify('info', '切分頁之後的通知'))
  await act(() => new Promise<void>((r) => setTimeout(r, 6600)))
  assert.equal(useStore.getState().notices.length, 0)
  await act(async () => useStore.getState().setRightTab('chat'))
})

test('焦點停在通知上時切到終端分頁：繼續暫停，6 秒後還在', { timeout: 30_000 }, async () => {
  await mountChat()
  const close = document.querySelector<HTMLElement>('.notice button')!
  await act(async () => close.focus())
  await act(async () => useStore.getState().setRightTab('terminal'))
  await until(() => document.querySelector('.notices-slot') === null, '通知搬出對話欄')
  await act(() => new Promise<void>((r) => setTimeout(r, 6600)))
  assert.equal(document.activeElement, close)
  assert.equal(useStore.getState().notices.length, 1)
  await act(async () => useStore.getState().setRightTab('chat'))
})

test('通知搬進 .notices-host 後，沒有樣式還把 .notices 當成 .app 的直接子層', async () => {
  const call = await readFile(new URL('./voiceCall.css', import.meta.url), 'utf8')
  assert.match(call, /\.vc-bar\) > \.notices-host \.notices \{\s*bottom: calc\(100px/)
  assert.doesNotMatch(css + call, /\.app[^{}]*> \.notices[ ,{]/)
})

test('通知再多再長也只占對話欄的一部分，超出的在框內捲，輸入區不被擠出畫面', () => {
  const slot = /\n\.notices-slot \{([^}]*)\}/.exec(css)![1]!
  assert.match(slot, /flex: 0 1 auto;/)
  assert.match(slot, /min-height: 0;/)
  assert.match(slot, /max-height: 30%;/)
  const stack = /\.notices-slot \.notices \{([^}]*)\}/.exec(css)![1]!
  assert.match(stack, /min-height: 0;/)
  assert.match(stack, /overflow-y: auto;/)
})

function Keyed() {
  const id = useStore((s) => s.selectedBotId)
  return <ChatPanel key={id} onOpenSidebar={() => {}} />
}

test('切換 bot 或切到終端分頁：通知是同一個節點，焦點留在上面', async () => {
  mockApi(sharedMock)
  resetStoreForTest()
  useStore.setState({
    bots: ['b1', 'b2'].map((id) => ({ id, name: id, project_id: 'p1', kind: 'claude' }) as Bot),
    projects: [{ id: 'p1', name: 'p', path: '/p', host: 'local' } as unknown as Project],
    selectedBotId: 'b1',
    notices: [],
  } as never)
  await mount(
    <>
      <Keyed />
      <Notices />
    </>,
  )
  await until(() => document.querySelector('.notices-slot') !== null, '對話欄畫出來')
  await act(async () => useStore.getState().notify('error', '儲存失敗'))
  const toast = document.querySelector<HTMLElement>('.notice')!
  const firstSlot = toast.closest('.notices-slot')
  assert.ok(firstSlot)
  const close = toast.querySelector('button')!
  await act(async () => close.focus())
  await act(async () => useStore.setState({ selectedBotId: 'b2' } as never))
  await until(() => ![null, firstSlot].includes(document.querySelector('.notices-slot')), '換成 b2 的對話欄')
  assert.equal(document.querySelector('.notice'), toast)
  assert.ok(toast.closest('.notices-slot'), '在新的對話欄裡')
  assert.equal(document.activeElement, close)
  await act(async () => useStore.getState().setRightTab('terminal'))
  await until(() => document.querySelector('.notices-slot') === null, '切到終端')
  assert.equal(document.querySelector('.notice'), toast)
  assert.equal(document.activeElement, close)
  await act(async () => useStore.getState().setRightTab('chat'))
})

test('更新橫幅跟通知同一個位置：對話欄裡輸入區之前，切到終端是同一個節點、焦點還在', async () => {
  await mountChat()
  await act(async () => announceStaleBundle('/assets/index-NEW.js'))
  const banner = document.querySelector<HTMLElement>('.stale-bundle-banner')!
  const slot = banner.closest('.notices-slot')!
  const order = [...slot.parentElement!.children]
  assert.ok(order.indexOf(document.querySelector('.chat > .msg-list-wrap')!) < order.indexOf(slot))
  assert.ok(order.indexOf(slot) < order.indexOf(document.querySelector('.chat > .chat-dock')!))
  assert.equal(document.querySelector('.notices')!.nextElementSibling, banner)
  const reload = banner.querySelector<HTMLElement>('.stale-bundle-reload')!
  await act(async () => reload.focus())
  await act(async () => useStore.getState().setRightTab('terminal'))
  await until(() => document.querySelector('.notices-slot') === null, '切到終端')
  assert.equal(document.querySelector('.stale-bundle-banner'), banner)
  assert.equal(document.activeElement, reload)
  await act(async () => useStore.getState().setRightTab('chat'))
})

test('焦點在更新橫幅上、滑鼠停在通知上時換畫面：通知的暫停照樣解除', { timeout: 30_000 }, async () => {
  await mountChat()
  await act(async () => announceStaleBundle('/assets/index-NEW.js'))
  await act(async () => document.querySelector<HTMLElement>('.stale-bundle-reload')!.focus())
  await over(document.querySelector('.notice')!, 'pointerover')
  await act(async () => useStore.getState().setRightTab('terminal'))
  await until(() => document.querySelector('.notices-slot') === null, '切到終端')
  await act(() => new Promise<void>((r) => setTimeout(r, 6600)))
  assert.equal(useStore.getState().notices.length, 0)
  await act(async () => useStore.getState().setRightTab('chat'))
})

test('手機：更新橫幅不搬進對話欄，維持原本置中的卡片', async () => {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q === PHONE_QUERY, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    await mountChat()
    await act(async () => announceStaleBundle('/assets/index-NEW.js'))
    const banner = document.querySelector('.stale-bundle-banner')!
    assert.equal(banner.closest('.chat'), null)
    assert.equal(banner.querySelector('.stale-bundle-first'), null)
  } finally {
    window.matchMedia = original
  }
})
