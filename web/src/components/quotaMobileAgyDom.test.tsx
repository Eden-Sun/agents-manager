import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { QUOTA_EXHAUSTED_KEY, quotaPoolKey, setQuotaExhausted } from '../store/quotaExhausted'
import { QuotaStrip } from './QuotaStrip'

const C_KEY = quotaPoolKey('local|agy|', 'c')

const hoursAhead = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString()
const quotaWindow = (remaining: number, h: number) => ({
  used_pct: 100 - remaining,
  resets_at: hoursAhead(h),
  low: remaining < 30,
  critical: remaining < 5,
  observed_at: null,
})

async function withPhone(run: () => Promise<void>) {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    await run()
  } finally {
    window.matchMedia = original
  }
}

type PhoneOverride = { g?: Partial<{ five: ReturnType<typeof quotaWindow>; week: ReturnType<typeof quotaWindow> }>; c?: Partial<{ five: ReturnType<typeof quotaWindow>; week: ReturnType<typeof quotaWindow> }> }

async function mountPhone(o: PhoneOverride = {}) {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await act(async () => {
    useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
    useStore.setState((s) => ({
      quota: {
        ...s.quota,
        agy: {
          five_hour: o.g?.five ?? quotaWindow(100, 4),
          seven_day: o.g?.week ?? quotaWindow(84, 100),
          fable: null,
          argon_weekly: null,
          claude_gpt_five_hour: o.c?.five ?? quotaWindow(100, 4),
          claude_gpt_weekly: o.c?.week ?? quotaWindow(5, 100),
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
  await until(() => document.querySelector('.quota-hp.agy') !== null, '一格 agy')
}

const poolNames = (cell: HTMLElement) => [...cell.querySelectorAll('.quota-mobile-pool-name')].map((n) => n.textContent)

virtualMockTime()
before(setupDom)
afterEach(async () => {
  setQuotaExhausted(C_KEY, false, null)
  localStorage.removeItem(QUOTA_EXHAUSTED_KEY)
  await unmountAll()
  localStorage.clear()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

it('手機 AGY：G 與 C 小卡並排，池名在上、binding % 在中、底邊量表在下，不再有另一窗小字或卡上開關', async () => {
  await withPhone(async () => {
    await mountPhone()
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(poolNames(cell), ['G', 'C'])
    const pcts = [...cell.querySelectorAll('.quota-mobile-pool-pct')].map((n) => n.textContent)
    assert.deepEqual(pcts, ['84%', '5%'], '百分比只有數字；週窗刻度標在池名旁（週窗在 7 天以上為 7d）')
    assert.deepEqual([...cell.querySelectorAll('.quota-mobile-pool-head .quota-pool-week-scale')].map((n) => n.textContent), ['7d', '7d'])
    assert.equal(cell.querySelectorAll('.quota-mobile-pool-bar').length, 2, '每卡一條底邊量表')
    assert.equal(cell.querySelector('.quota-mobile-pool .quota-pool-toggle'), null, '手機小卡不放已用盡開關')
    assert.doesNotMatch(cell.textContent ?? '', /5h 100%/, '不再顯示另一窗小字')
    assert.equal(cell.querySelector('.quota-compact-win'), null, '不再顯示單窗緊縮列')
    assert.ok(cell.classList.contains('agy-g-head'), 'G 小卡在場時整格帶 agy-g-head（手機 CSS 據此隱藏獨立的 .quota-head 列）')
    const gCard = cell.querySelector<HTMLElement>('.quota-mobile-pool.pool-g')!
    assert.ok(gCard, 'G 小卡在場')
    const gHead = gCard.querySelector('.quota-mobile-pool-head .quota-agy-head')
    assert.ok(gHead, 'G 小卡頭列裡有 icon＋身份')
    assert.ok(gHead.querySelector('.quota-kind-icon svg'), 'G 卡頭列有 agy icon')
    assert.equal(gHead.querySelector('.quota-identity')?.textContent, 'ag0', 'G 卡頭列顯示身份 ag0')
    assert.equal(gCard.querySelector('.quota-mobile-pool-name')?.textContent, 'G', '池名仍是 G，與 icon／身份並排')
    assert.equal(cell.querySelector('.quota-mobile-pool.pool-c .quota-agy-head'), null, 'C 小卡不放 icon／身份')
  })
})

it('手機 AGY：5h 為 binding 時週窗仍標 7d／3d／1d，依剩餘時間縮放', async () => {
  await withPhone(async () => {
    await mountPhone({
      g: { five: quotaWindow(3, 4), week: quotaWindow(84, 60) },
      c: { five: quotaWindow(100, 4), week: quotaWindow(5, 12) },
    })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    const scales = [...cell.querySelectorAll('.quota-mobile-pool .quota-pool-scale')].map((n) => n.textContent)
    assert.deepEqual(scales, ['3d', '1d'], 'G 週窗 60h→3d、C 週窗 12h→1d，即使顯示的是 5h 數字也要標')
    const pcts = [...cell.querySelectorAll('.quota-mobile-pool-pct')].map((n) => n.textContent)
    assert.deepEqual(pcts, ['3%', '5%'], '百分比只有數字，週窗刻度標在池名旁，不混進百分比')
    const tags = [...cell.querySelectorAll('.quota-mobile-pool-head .quota-pool-week-scale')]
    assert.deepEqual(tags.map((n) => n.textContent), ['3d', '1d'])
    assert.ok(tags.every((n) => /週窗（7d）/.test(n.getAttribute('title') ?? '')), '刻度標籤的 tooltip 說明是週窗')
    assert.ok(tags.every((n) => /週窗（7d）/.test(n.getAttribute('aria-label') ?? '')), '刻度標籤的 aria-label 說明是週窗')
  })
})

it('手機 AGY：週窗超過 3 天時手機仍標 7d', async () => {
  await withPhone(async () => {
    await mountPhone({ g: { five: quotaWindow(100, 4), week: quotaWindow(84, 100) } })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    const scales = [...cell.querySelectorAll('.quota-mobile-pool .quota-pool-scale')].map((n) => n.textContent)
    assert.deepEqual(scales, ['7d', '7d'])
  })
})

it('手機 AGY：C 標記已用盡時只剩 G 小卡，解除後 C 回來', async () => {
  await withPhone(async () => {
    setQuotaExhausted(C_KEY, true, 5)
    await mountPhone()
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(poolNames(cell), ['G'], 'C 已用盡時手機只剩 G')
    assert.ok(cell.classList.contains('agy-g-head'), '只剩 G 時仍帶 agy-g-head')
    assert.equal(cell.querySelector('.quota-mobile-pool.pool-g .quota-agy-head .quota-identity')?.textContent, 'ag0', '只剩 G 時 icon＋身份仍在 G 卡頭列')
    setQuotaExhausted(C_KEY, false, null)
    await until(() => poolNames(cell).length === 2, '解除後 C 回來')
    assert.deepEqual(poolNames(cell), ['G', 'C'])
  })
})

it('手機 Claude 與 Codex 不變：仍是單窗緊縮列，沒有小卡', async () => {
  await withPhone(async () => {
    await mountPhone()
    const claude = document.querySelector<HTMLElement>('.quota-hp.claude')!
    assert.ok(claude, 'claude 格在')
    assert.equal(claude.querySelector('.quota-mobile-pool'), null)
    assert.ok(claude.querySelector('.quota-compact-win'), 'claude 維持單窗顯示')
    const codex = document.querySelector<HTMLElement>('.quota-hp.codex')!
    assert.ok(codex, 'codex 格在')
    assert.equal(codex.querySelector('.quota-mobile-pool'), null)
  })
})
