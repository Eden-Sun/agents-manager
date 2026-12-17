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

const cardOf = (name: string) =>
  [...document.querySelectorAll<HTMLElement>('.quota-hp.claude')].find((el) => el.querySelector('.quota-identity')?.textContent === name)

const popFirstLabel = () => document.querySelector<HTMLButtonElement>('.quota-pop-row button[aria-label^="上移"]')?.getAttribute('aria-label')

async function openSetup() {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  useStore.setState({ identities: ['cc10', 'cc2', 'cc0', 'cc1'].map(ident) } as never)
  await useStore.getState().loadQuota()
  await mount(<QuotaStrip />)
  await until(() => document.querySelectorAll('.quota-hp.claude').length >= 4, '四個 claude 身份的格畫出來')
}

test('點 cc10 的格開 popover：cc10 排第一並標 pinned，存的排序不動', async () => {
  await openSetup()
  await click(cardOf('cc10')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開了')
  assert.equal(popFirstLabel(), '上移 claude · cc10')
  assert.ok(document.querySelector('.quota-pop-row.pinned'), '第一列帶 pinned')
  assert.equal(document.querySelectorAll('.quota-pop-row.pinned').length, 1)
  const rest = [...document.querySelectorAll<HTMLButtonElement>('.quota-pop-row button[aria-label^="上移 claude · cc"]')]
    .map((b) => b.getAttribute('aria-label') ?? '')
    .filter((l) => /^上移 claude · cc(0|1|2|10)$/.test(l))
  assert.deepEqual(rest, ['上移 claude · cc10', '上移 claude · cc0', '上移 claude · cc1', '上移 claude · cc2'])
  assert.equal(localStorage.getItem('am.quotaEntryOrder'), null)
})

test('點另一張格換 pin：點 cc0 後 cc0 排第一；關掉再開不殘留 pin', async () => {
  await openSetup()
  await click(cardOf('cc10')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開了')
  await click(cardOf('cc10')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') === null, 'popover 關了')
  await click(cardOf('cc0')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 再開')
  assert.equal(popFirstLabel(), '上移 claude · cc0')
  assert.equal(document.querySelectorAll('.quota-pop-row.pinned').length, 1)
  assert.ok(document.querySelector('.quota-pop-row.pinned button[aria-label="上移 claude · cc0"]'))
})

test('pin 之後按 ↑ 只改存的排序，pinned 列仍在最上面', async () => {
  await openSetup()
  await click(cardOf('cc10')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開了')
  await click(document.querySelector<HTMLButtonElement>('button[aria-label="上移 claude · cc10"]')!)
  await until(() => localStorage.getItem('am.quotaEntryOrder') !== null, '排序存進 localStorage')
  const saved = JSON.parse(localStorage.getItem('am.quotaEntryOrder') ?? '[]') as string[]
  assert.ok(saved.indexOf('local|claude|cc10') < saved.indexOf('local|claude|cc2'), saved.join(','))
  assert.equal(popFirstLabel(), '上移 claude · cc10')
})
