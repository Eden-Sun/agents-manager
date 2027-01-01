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
    Reflect.deleteProperty(HTMLElement.prototype, 'getBoundingClientRect')
    assert.equal(Object.hasOwn(HTMLElement.prototype, 'getBoundingClientRect'), false)
  }
})
