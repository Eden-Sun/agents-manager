import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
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

async function mountPhone() {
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

it('手機 AGY：G 與 C 小卡並排，各顯示 binding 窗與另一窗小字', async () => {
  await withPhone(async () => {
    await mountPhone()
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(poolNames(cell), ['G', 'C'])
    const cards = [...cell.querySelectorAll('.quota-mobile-pool')]
    assert.match(cards[0].textContent ?? '', /84%/)
    assert.match(cards[0].textContent ?? '', /5h 100%/)
    assert.match(cards[1].textContent ?? '', /5%/)
    assert.match(cards[1].textContent ?? '', /5h 100%/)
    assert.ok(cell.querySelector('.quota-mobile-pool.pool-c .quota-pool-toggle input'), 'C 卡上有已用盡開關')
    assert.equal(cell.querySelector('.quota-compact-win'), null, '不再顯示單窗緊縮列')
  })
})

it('手機 AGY：C 標記已用盡時只剩 G 小卡；在卡上勾 C 也只隱藏 C', async () => {
  await withPhone(async () => {
    setQuotaExhausted(C_KEY, true, 5)
    await mountPhone()
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(poolNames(cell), ['G'], 'C 已用盡時手機只剩 G')
    setQuotaExhausted(C_KEY, false, null)
    await until(() => poolNames(cell).length === 2, '解除後 C 回來')
    await click(cell.querySelector<HTMLInputElement>('.quota-mobile-pool.pool-c .quota-pool-toggle input')!)
    await until(() => poolNames(cell).length === 1, '卡上勾 C 後只剩 G')
    assert.deepEqual(poolNames(cell), ['G'])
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
