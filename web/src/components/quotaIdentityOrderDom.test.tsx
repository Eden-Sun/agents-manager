import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import type { Identity } from '../api/types'
import { QuotaStrip } from './QuotaStrip'
import { setQuotaOrder } from '../lib/quotaOrder'

virtualMockTime()
afterEach(async () => {
  setQuotaOrder([])
  localStorage.removeItem('am.quotaEntryOrder')
  await unmountAll()
})
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const ident = (name: string): Identity => ({ name, kind: 'claude', env: {}, args: [] })

test('claude 身份照自然順序排：cc0、cc1、cc2、cc10（不是字典序的 cc10 排在 cc2 前）', async () => {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  useStore.setState({ identities: ['cc10', 'cc2', 'cc0', 'cc1'].map(ident) } as never)
  await useStore.getState().loadQuota()
  await mount(<QuotaStrip />)
  await until(() => document.querySelectorAll('.quota-hp.claude').length >= 4, '四個 claude 身份的格畫出來')
  const order = [...document.querySelectorAll<HTMLElement>('.quota-hp.claude')].map((el) => el.querySelector('.quota-identity')?.textContent)
  assert.deepEqual(order.slice(0, 4), ['cc0', 'cc1', 'cc2', 'cc10'], JSON.stringify(order))
})

test('popover 的上下移按鈕可以調整額度條排序，並存進 localStorage', async () => {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  useStore.setState({ identities: ['cc10', 'cc2', 'cc0', 'cc1'].map(ident) } as never)
  await useStore.getState().loadQuota()
  await mount(<QuotaStrip />)
  await until(() => document.querySelectorAll('.quota-hp.claude').length >= 4, '四個 claude 身份的格畫出來')
  await click(document.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開了')
  const down = document.querySelector<HTMLButtonElement>('button[aria-label="下移 claude · cc0"]')!
  assert.ok(down, 'cc0 那列有下移按鈕')
  await click(down)
  await until(() => {
    const order = [...document.querySelectorAll<HTMLElement>('.quota-hp.claude')].map((el) => el.querySelector('.quota-identity')?.textContent)
    return order[0] === 'cc1' && order[1] === 'cc0'
  }, 'cc0 換到 cc1 後面')
  const saved = JSON.parse(localStorage.getItem('am.quotaEntryOrder') ?? '[]') as string[]
  assert.ok(saved.indexOf('local|claude|cc1') < saved.indexOf('local|claude|cc0'), `存的順序 cc1 在 cc0 前：${saved.join(',')}`)
  localStorage.removeItem('am.quotaEntryOrder')
})
