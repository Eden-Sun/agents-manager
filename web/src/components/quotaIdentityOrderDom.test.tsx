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

test('popover 的左右移按鈕可以調整額度條排序，並存進 localStorage', async () => {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  useStore.setState({ identities: ['cc10', 'cc2', 'cc0', 'cc1'].map(ident) } as never)
  await useStore.getState().loadQuota()
  await mount(<QuotaStrip />)
  await until(() => document.querySelectorAll('.quota-hp.claude').length >= 4, '四個 claude 身份的格畫出來')
  await click(document.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開了')
  const down = document.querySelector<HTMLButtonElement>('button[aria-label="右移 claude · cc0"]')!
  assert.ok(down, 'cc0 那列有右移按鈕')
  await click(down)
  await until(() => {
    const order = [...document.querySelectorAll<HTMLElement>('.quota-hp.claude')].map((el) => el.querySelector('.quota-identity')?.textContent)
    return order[0] === 'cc1' && order[1] === 'cc0'
  }, 'cc0 換到 cc1 後面')
  const saved = JSON.parse(localStorage.getItem('am.quotaEntryOrder') ?? '[]') as string[]
  assert.ok(saved.indexOf('local|claude|cc1') < saved.indexOf('local|claude|cc0'), `存的順序 cc1 在 cc0 前：${saved.join(',')}`)
  localStorage.removeItem('am.quotaEntryOrder')
})

const startingQuota = (used: number) => ({ five_hour: null, seven_day: { used_pct: used, resets_at: null, low: false, critical: false }, fable: null, updated_at: new Date().toISOString(), stale: false, host: 'm4p' })

async function mountStarting(quota: Record<string, unknown>, focusIdentity: string | null = 'cc0') {
  resetStoreForTest()
  useStore.setState({ quota, identities: [ident('cc0')] } as never)
  await mount(<QuotaStrip host="m4p" focusKind="claude" focusIdentity={focusIdentity} />)
  await until(() => document.querySelector('.quota-hp.claude') !== null, '額度列畫出來')
  return [...document.querySelectorAll<HTMLElement>('.quota-hp.claude')]
}

test('身份表還沒到時，裸 claude 與殘留的 claude:cc0 是同一個帳號，只畫一格', async () => {
  const cells = await mountStarting({ 'm4p/claude': startingQuota(18), 'm4p/claude:cc0': startingQuota(17), 'm4p/claude:cc1': startingQuota(50) })
  assert.deepEqual(cells.map((el) => el.querySelector('.quota-identity')?.textContent), ['cc0', 'cc1'])
  assert.deepEqual(cells.map((el) => el.classList.contains('focused')), [true, false])
})

test('身份表還沒到、只有裸 claude 時，cc0 的 bot 仍標示那一格', async () => {
  const cells = await mountStarting({ 'm4p/claude': startingQuota(18), 'm4p/claude:cc1': startingQuota(50) })
  assert.deepEqual(cells.map((el) => el.classList.contains('focused')), [true, false])
})

test('身份表還沒到、裸 claude 併進 cc0 那格時，沒設身份的 bot 仍標示那一格', async () => {
  const cells = await mountStarting({ 'm4p/claude': startingQuota(18), 'm4p/claude:cc0': startingQuota(17), 'm4p/claude:cc1': startingQuota(50) }, null)
  assert.deepEqual(cells.map((el) => el.classList.contains('focused')), [true, false])
})
