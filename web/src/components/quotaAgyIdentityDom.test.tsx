import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import type { Identity } from '../api/types'
import { QuotaStrip } from './QuotaStrip'

virtualMockTime()
afterEach(async () => {
  await unmountAll()
})
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const agyIdent = (name: string): Identity => ({ name, kind: 'agy', env: { HOME: `$HOME/.agy-${name}` }, args: [] })
const win = { used_pct: 10, low: false, critical: false, resets_at: '2026-11-20T00:00:00.000Z', observed_at: '2026-11-15T00:00:00.000Z' }
const agyQuota = (used: number) => ({ five_hour: { ...win, used_pct: used }, seven_day: { ...win, used_pct: used }, fable: null, reset_credits: null, limit_hit: null, plan: null, account: null, host: 'local', source: 'agy-usage', stale: false, updated_at: '2026-11-15T00:00:00.000Z' })

test('agy 身份每個一格、標身份名；還沒有讀數的身份也列出來', async () => {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  useStore.setState({ identities: [agyIdent('ag1'), agyIdent('ag2')] } as never)
  await useStore.getState().loadQuota()
  useStore.setState({ quota: { agy: agyQuota(40), 'agy:ag1': agyQuota(25) } } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelectorAll('.quota-hp.agy').length >= 3, '預設 agy 加兩個身份的格畫出來')
  const names = [...document.querySelectorAll<HTMLElement>('.quota-hp.agy')].map((el) => el.querySelector('.quota-identity')?.textContent ?? '')
  assert.ok(names.includes('ag1') && names.includes('ag2'), JSON.stringify(names))
  const ag1 = [...document.querySelectorAll<HTMLElement>('.quota-hp.agy')].find((el) => el.querySelector('.quota-identity')?.textContent === 'ag1')
  const title = ag1?.querySelector('.quota-bars-open')?.getAttribute('aria-label') ?? ''
  assert.ok(title.includes('agy · ag1'), title || 'no ag1 cell')
})

test('手機 compact 模式下預設 agy 仍顯示 ag0，不因 entry.identity 為 null 被隱藏', async () => {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    mockApi(sharedMock)
    await useStore.getState().refreshState()
    useStore.setState({ identities: [agyIdent('ag2')] } as never)
    await useStore.getState().loadQuota()
    useStore.setState({ quota: { agy: agyQuota(40), 'agy:ag2': agyQuota(25) } } as never)
    await mount(<QuotaStrip />)
    await until(() => document.querySelectorAll('.quota-hp.agy').length >= 2, 'compact 下預設與 ag2 都畫出來')
    const names = [...document.querySelectorAll<HTMLElement>('.quota-hp.agy')].map((el) => el.querySelector('.quota-identity')?.textContent ?? '')
    assert.ok(names.includes('ag0') && names.includes('ag2'), JSON.stringify(names))
  } finally {
    window.matchMedia = original
  }
})
