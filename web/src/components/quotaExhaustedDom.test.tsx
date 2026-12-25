import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mockApi, mount, act, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { QUOTA_EXHAUSTED_KEY, setQuotaExhausted } from '../store/quotaExhausted'
import { QuotaStrip } from './QuotaStrip'

const mock = sharedMock
const STRIP_KEY = 'local|claude|cc0'

const disk = (): Record<string, number | null> => JSON.parse(localStorage.getItem(QUOTA_EXHAUSTED_KEY) ?? '{}')
const cc0Cell = () => document.querySelector<HTMLElement>('.quota-hp.claude:not(.exhausted-mini)')!
async function markViaPop(cell: HTMLElement) {
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  await click(document.querySelector<HTMLInputElement>('.quota-pop input[type=checkbox]')!)
}
const popBox = () => document.querySelector<HTMLInputElement>('.quota-pop input[type=checkbox]')!
const mini = () => document.querySelector('.quota-hp.exhausted-mini.claude')

async function otherTabWrites(map: Record<string, number | null>) {
  localStorage.setItem(QUOTA_EXHAUSTED_KEY, JSON.stringify(map))
  await act(async () => {
    window.dispatchEvent(new StorageEvent('storage', { key: QUOTA_EXHAUSTED_KEY }))
  })
}

async function open() {
  mockApi(mock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.claude') !== null, '額度條畫出來')
}

virtualMockTime()
afterEach(async () => {
  if (Object.keys(disk()).length) await otherTabWrites({})
  await unmountAll()
  localStorage.clear()
})
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

it('面板勾「已用盡」：存基準（當下 7d 剩餘）、格子縮成淡色小格但名字照常、底下的 Bot 不收起來；再勾解除', async () => {
  const quotas = (mock as unknown as { quota: Record<string, { five_hour: Record<string, unknown>; seven_day: Record<string, unknown> }> }).quota
  const q = quotas.claude
  const saved = { five: { ...q.five_hour }, seven: { ...q.seven_day } }
  q.seven_day = { ...q.seven_day, used_pct: 100, low: true, critical: true }
  q.five_hour = { ...q.five_hour, used_pct: 40, low: false, critical: false }
  try {
    await open()
    assert.equal(cc0Cell().querySelector('input'), null, '額度列不放勾選框')
    await markViaPop(cc0Cell())
    await until(() => STRIP_KEY in disk(), '寫進 localStorage')
    assert.equal(disk()[STRIP_KEY], 0, '基準＝標記當下 7d 剩餘 0%')
    await until(() => mini() !== null, '縮成淡色小格')
    assert.ok(mini()!.textContent?.includes('cc0'), '縮小後仍看得出是 cc0')
    assert.equal(mini()!.querySelector('input'), null, '小格裡沒有勾選框')
    const cells = [...document.querySelectorAll('.quota-hp')]
    assert.equal(cells[cells.length - 1], mini(), '排在其他格之後')
    assert.equal(useStore.getState().hiddenBotIds.length, 0, 'Bot 不收起來')
    assert.match(mini()!.getAttribute('title') ?? '', /已用盡/)
    await click(document.querySelector('.quota-hp.codex .quota-bars-open')!)
    await until(() => document.querySelector('.quota-pop') === null, '關掉面板')
    await click(mini()!.querySelector('button')!)
    await until(() => document.querySelector('.quota-pop') !== null, '點小符號開 popover')
    assert.equal(popBox().checked, true, 'popover 那格也已勾')
    assert.equal(document.querySelector('.quota-pop .quota-disable-note')!.textContent, '已用盡')
    await click(popBox())
    await until(() => !(STRIP_KEY in disk()), '解除後從 localStorage 拿掉')
    await until(() => mini() === null, '解除後展開回完整格子')
  } finally {
    q.five_hour = saved.five
    q.seven_day = saved.seven
  }
})

it('標記超過 1 顆時：兩顆都縮成淡色小格，名字照常可見', async () => {
  await open()
  await markViaPop(cc0Cell())
  await until(() => mini() !== null, '第一顆縮起來')
  await click(document.querySelector('.quota-hp.codex .quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') === null, '先關掉 cc0 面板')
  await click(document.querySelector('.quota-hp.codex .quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'codex popover 開啟')
  await click(document.querySelector<HTMLInputElement>('.quota-pop input[type=checkbox]')!)
  await until(() => document.querySelectorAll('.quota-hp.exhausted-mini').length === 2, '兩顆都縮起來')
  assert.equal(document.querySelector('.quota-exhausted-minis'), null, '不再有 minis 包起來排兩排')
  const minis = [...document.querySelectorAll('.quota-hp.exhausted-mini')]
  assert.ok(minis[0]!.textContent?.includes('cc0') && minis[1]!.textContent?.includes('codex'), '兩顆小格都看得出是誰')
  const openRow = document.querySelector('.quota-open')!
  assert.equal(openRow.lastElementChild, minis[1], '最後一格是 codex 小格')
})

it('7d 額度增加後自動展開：基準 0% 時標記，讀數回升到剩 60% 就解除已用盡', async () => {
  const quotas = (mock as unknown as { quota: Record<string, { seven_day: Record<string, unknown> }> }).quota
  const q = quotas.claude
  const saved = { ...q.seven_day }
  q.seven_day = { ...q.seven_day, used_pct: 100, low: true, critical: true }
  try {
    await open()
    await markViaPop(cc0Cell())
    await until(() => mini() !== null, '先縮起來')
    q.seven_day = { ...saved, used_pct: 40, low: false, critical: false }
    await act(async () => {
      await useStore.getState().loadQuota()
    })
    await until(() => mini() === null, '7d 回升後自動展開')
    assert.equal(STRIP_KEY in disk(), false, '自動解除後 localStorage 也拿掉')
    assert.ok(cc0Cell() !== null, '展開回完整格子')
  } finally {
    q.seven_day = saved
  }
})

it('7d 還沒增加就不展開：讀數仍是剩 0% 時一直維持小符號', async () => {
  const quotas = (mock as unknown as { quota: Record<string, { seven_day: Record<string, unknown> }> }).quota
  const q = quotas.claude
  const saved = { ...q.seven_day }
  q.seven_day = { ...q.seven_day, used_pct: 100, low: true, critical: true }
  try {
    await open()
    await markViaPop(cc0Cell())
    await until(() => mini() !== null, '縮起來')
    await act(async () => {
      await useStore.getState().loadQuota()
    })
    await new Promise((r) => setTimeout(r, 50))
    assert.ok(mini() !== null, '7d 沒增加就一直縮著')
    assert.equal(disk()[STRIP_KEY], 0)
  } finally {
    q.seven_day = saved
  }
})

it('別的分頁標記了：storage 事件讓這一頁跟上並縮成小符號', async () => {
  await open()
  await otherTabWrites({ [STRIP_KEY]: 100 })
  await until(() => mini() !== null, '別的分頁標記後縮起來')
  await otherTabWrites({})
  await until(() => mini() === null, '別的分頁解除後展開')
})

it('這個分頁勾 cc0，不能洗掉別的分頁剛勾、這個分頁還沒收到事件的 cc1', async () => {
  await open()
  localStorage.setItem(QUOTA_EXHAUSTED_KEY, JSON.stringify({ 'local|claude|cc1': null }))
  await markViaPop(cc0Cell())
  await until(() => STRIP_KEY in disk(), '寫進 localStorage')
  assert.ok('local|claude|cc1' in disk(), '別的分頁的 cc1 還在，沒被整份覆寫洗掉')
  setQuotaExhausted(STRIP_KEY, false, null)
})
