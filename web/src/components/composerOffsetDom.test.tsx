import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { advanceMockTime, sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { ChatPanel } from './ChatPanel'

virtualMockTime()
afterEach(unmountAll)
before(setupDom)
after(async () => {
  await advanceMockTime(3000)
  resetStoreForTest()
  await teardownDom()
})

const offset = () => document.documentElement.style.getPropertyValue('--composer-bottom-offset')
const left = () => document.documentElement.style.getPropertyValue('--composer-left')

test('切到終端再切回對話：輸入區高度變數跟著新的輸入區重新量', async () => {
  mockApi({
    upload: (...args) => sharedMock.upload(...args),
    request: (method, path, body) => (method === 'GET' && /\/bots\/[^/]+\/messages(?:\?|$)/.test(path)
      ? Promise.resolve({ messages: [], has_more: false })
      : sharedMock.request(method, path, body)),
  })
  await useStore.getState().refreshState()
  const bot = useStore.getState().bots[0]
  assert.ok(bot)
  let height = 80
  const real = HTMLElement.prototype.getBoundingClientRect
  HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
    const r = real.call(this)
    return this.classList.contains('chat-dock') ? ({ ...r, height, toJSON: () => ({}) } as DOMRect) : r
  }
  try {
    await act(async () => useStore.setState({ selectedBotId: bot.id }))
    await mount(<ChatPanel onOpenSidebar={() => {}} />)
    await until(() => offset() === '80px', '第一次量到 80px')
    await act(async () => useStore.getState().setRightTab('terminal'))
    await until(() => document.querySelector('.chat-dock') === null, '離開對話分頁')
    height = 120
    await act(async () => useStore.getState().setRightTab('chat'))
    await until(() => document.querySelector('.chat-dock') !== null, '回到對話分頁')
    await until(() => offset() === '120px', '回來後重新量到 120px', 2000)
  } finally {
    HTMLElement.prototype.getBoundingClientRect = real
  }
})

test('輸入區左緣變數跟著對話欄量；離開對話分頁後移除', async () => {
  mockApi({
    upload: (...args) => sharedMock.upload(...args),
    request: (method, path, body) => (method === 'GET' && /\/bots\/[^/]+\/messages(?:\?|$)/.test(path)
      ? Promise.resolve({ messages: [], has_more: false })
      : sharedMock.request(method, path, body)),
  })
  await useStore.getState().refreshState()
  const bot = useStore.getState().bots[0]
  assert.ok(bot)
  const real = HTMLElement.prototype.getBoundingClientRect
  HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
    const r = real.call(this)
    return this.classList.contains('chat-dock') ? ({ ...r, height: 80, left: 296, toJSON: () => ({}) } as DOMRect) : r
  }
  try {
    await act(async () => useStore.setState({ selectedBotId: bot.id }))
    await mount(<ChatPanel onOpenSidebar={() => {}} />)
    await until(() => left() === '296px', '輸入區左緣量到 296px')
    await act(async () => useStore.getState().setRightTab('terminal'))
    await until(() => document.querySelector('.chat-dock') === null, '離開對話分頁')
    await until(() => left() === '', '離開後移除左緣變數')
  } finally {
    HTMLElement.prototype.getBoundingClientRect = real
  }
})

test('輸入區上方多出一條條列時，--composer-chrome-h 不必等 dock 變高就更新', async () => {
  mockApi({
    upload: (...args) => sharedMock.upload(...args),
    request: (method, path, body) => (method === 'GET' && /\/bots\/[^/]+\/messages(?:\?|$)/.test(path)
      ? Promise.resolve({ messages: [], has_more: false })
      : sharedMock.request(method, path, body)),
  })
  await useStore.getState().refreshState()
  const bot = useStore.getState().bots[0]
  assert.ok(bot)
  const chrome = () => document.documentElement.style.getPropertyValue('--composer-chrome-h')
  const rect = (top: number, bottom: number) => ({ top, bottom, height: bottom - top, left: 296, right: 600, width: 304, x: 296, y: top, toJSON: () => ({}) }) as DOMRect
  let probeTop: number | null = null
  const real = HTMLElement.prototype.getBoundingClientRect
  HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
    const dock = document.querySelector('.chat-dock')
    if (this.classList.contains('chat-dock')) return rect(300, 380)
    if (this.classList.contains('probe-bar') && probeTop !== null) return rect(probeTop, probeTop + 30)
    if (dock && this.parentElement === dock.parentElement && !this.classList.contains('msg-list-wrap')) return rect(300, 300)
    return real.call(this)
  }
  try {
    await act(async () => {
      useStore.getState().setRightTab('chat')
      useStore.setState({ selectedBotId: bot.id })
    })
    await mount(<ChatPanel onOpenSidebar={() => {}} />)
    await act(async () => {})
    assert.equal(chrome(), '80px')
    probeTop = 250
    const dock = document.querySelector('.chat-dock')!
    const bar = document.createElement('div')
    bar.className = 'probe-bar'
    dock.parentElement!.insertBefore(bar, dock)
    await act(async () => {})
    assert.equal(chrome(), '130px')
  } finally {
    HTMLElement.prototype.getBoundingClientRect = real
  }
})
