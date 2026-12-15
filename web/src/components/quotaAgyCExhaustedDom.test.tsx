import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { QUOTA_EXHAUSTED_KEY } from '../store/quotaExhausted'
import { QuotaStrip } from './QuotaStrip'

const C_KEY = 'local|agy|:c'

const disk = (): Record<string, number | null> => JSON.parse(localStorage.getItem(QUOTA_EXHAUSTED_KEY) ?? '{}')
const cell = () => document.querySelector<HTMLElement>('.quota-hp.agy')!
const poolNames = () => [...cell().querySelectorAll('.quota-pool-card .quota-window-name')].map((n) => n.textContent?.trim())
const stripCToggle = () => document.querySelector<HTMLInputElement>('.quota-hp.agy .quota-pool-toggle input')!

const hoursAhead = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString()
const quotaWindow = (remaining: number, h: number) => ({
  used_pct: 100 - remaining,
  resets_at: hoursAhead(h),
  low: remaining < 30,
  critical: remaining < 5,
  observed_at: null,
})

async function mountAgy() {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await act(async () => {
    useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
    useStore.setState((s) => ({
      quota: {
        ...s.quota,
        agy: {
          five_hour: quotaWindow(100, 4),
          seven_day: quotaWindow(84, 100),
          fable: null,
          argon_weekly: null,
          claude_gpt_five_hour: quotaWindow(100, 4),
          claude_gpt_weekly: quotaWindow(5, 100),
          reset_credits: null,
          limit_hit: null,
          plan: null,
          updated_at: new Date().toISOString(),
          source: 'agy-usage',
          account: null,
          host: 'local',
          stale: false,
        },
      },
    }) as never)
  })
  await mount(<QuotaStrip />)
  await until(() => cell() !== null, '一格 agy')
  await until(() => poolNames().length === 2, 'G 與 C 兩池都畫出來')
}

virtualMockTime()
before(setupDom)
afterEach(async () => {
  localStorage.setItem(QUOTA_EXHAUSTED_KEY, '{}')
  await act(async () => {
    window.dispatchEvent(new StorageEvent('storage', { key: QUOTA_EXHAUSTED_KEY }))
  })
  await unmountAll()
  localStorage.clear()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

it('條上勾 C：只隱藏 C 小卡，G 照常，基準存 C 池 7d 剩餘', async () => {
  await mountAgy()
  assert.deepEqual(poolNames(), ['G', 'C'])
  await click(stripCToggle())
  await until(() => C_KEY in disk(), 'C 池已用盡寫進 localStorage')
  assert.equal(disk()[C_KEY], 5, '基準＝標記當下 C 池 7d 剩餘 5%')
  await until(() => poolNames().length === 1, 'C 小卡從條上消失')
  assert.deepEqual(poolNames(), ['G'])
  assert.equal(document.querySelector('.quota-hp.exhausted-mini.agy'), null, '整格 AGY 沒有縮成小符號')
})

it('popover 解除 C：C 小卡回來', async () => {
  await mountAgy()
  await click(stripCToggle())
  await until(() => poolNames().length === 1, 'C 先隱藏')
  await click(cell().querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const popCToggle = document.querySelector<HTMLInputElement>('.quota-pop input[aria-label^="解除 C"]')!
  assert.ok(popCToggle, 'popover 有 C 池開關')
  assert.match(document.querySelector('.quota-pop')!.textContent ?? '', /C 已用盡/)
  await click(popCToggle)
  await until(() => !(C_KEY in disk()), '解除後 localStorage 拿掉 C 鍵')
  await click(cell().querySelector('.quota-bars-open')!)
  await until(() => poolNames().length === 2, 'C 小卡回到條上')
  assert.deepEqual(poolNames(), ['G', 'C'])
})

it('點 popover「標記 C 已用盡」文字只標記 C，不連動整格 AGY 已用盡', async () => {
  await mountAgy()
  await click(cell().querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const note = [...document.querySelectorAll<HTMLElement>('.quota-pop .quota-disable-note')].find((n) => n.textContent === '標記 C 已用盡')!
  assert.ok(note, 'C 開關文字在')
  await click(note)
  await until(() => C_KEY in disk(), '點文字也標記到 C 池')
  assert.equal('local|agy|' in disk(), false, '整格 AGY 沒有被標記已用盡')
  assert.equal(document.querySelector<HTMLElement>('.quota-hp.agy')!.classList.contains('exhausted-mini'), false)
})

it('C 池 7d 剩餘增加（重置）後自動解除，C 小卡重新出現', async () => {
  await mountAgy()
  await click(stripCToggle())
  await until(() => poolNames().length === 1, 'C 先隱藏')
  await act(async () => {
    useStore.setState((s) => ({ quota: { ...s.quota, agy: { ...s.quota.agy, claude_gpt_weekly: quotaWindow(80, 100) } } }) as never)
  })
  await until(() => poolNames().length === 2, 'C 池重置後自動重新出現')
  assert.equal(C_KEY in disk(), false, '自動解除後 localStorage 也拿掉')
})
