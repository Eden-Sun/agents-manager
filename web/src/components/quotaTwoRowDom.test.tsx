import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { QuotaStrip } from './QuotaStrip'

virtualMockTime()
afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

const hoursAhead = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString()
const win = (remaining: number, h: number) => ({
  used_pct: 100 - remaining,
  resets_at: hoursAhead(h),
  low: remaining < 30,
  critical: remaining < 5,
  observed_at: null,
})
const base = { reset_credits: null, limit_hit: null, plan: null, updated_at: new Date().toISOString(), stale: false, host: 'local' }

async function mountKind(kind: 'claude' | 'agy', quota: Record<string, unknown>) {
  mockApi(sharedMock)
  resetStoreForTest()
  useStore.setState({ quota: { [kind]: { ...base, ...quota } }, identities: [] } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector(`.quota-hp.${kind}`) !== null, `${kind} 格畫出來`)
  return document.querySelector<HTMLElement>(`.quota-hp.${kind}`)!
}

const names = (root: ParentNode, sel: string) => [...root.querySelectorAll(sel)].map((n) => {
  const clone = n.cloneNode(true) as HTMLElement
  clone.querySelector('.quota-agy-head')?.remove()
  return clone.textContent?.replace(/[⏱📅✦◆]/gu, '').trim()
})

const qLabels = (root: ParentNode) => [...root.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent)
const qNums = (root: ParentNode) => [...root.querySelectorAll('.q-num')].map((n) => n.textContent)

it('Claude：5h／7d／F 三列，第三列排到旁邊第二欄', async () => {
  const cell = await mountKind('claude', { five_hour: win(60, 2), seven_day: win(40, 100), fable: win(80, 100) })
  assert.deepEqual(qLabels(cell), ['5h', '7d', 'F'])
  assert.equal(cell.querySelectorAll('.q-track').length, 3)
  assert.equal(cell.querySelectorAll('.q-rows').length, 2, '第三列在第二欄')
  assert.deepEqual(qNums(cell), ['60%', '40%', '80%'])
})

it('Claude：沒有 Fable 時只剩 5h 與 7d 兩列', async () => {
  const cell = await mountKind('claude', { five_hour: win(60, 2), seven_day: win(40, 100), fable: null })
  assert.deepEqual(qLabels(cell), ['5h', '7d'])
})

it('Claude：沒有 5h 讀數時只畫 7d 單條', async () => {
  const cell = await mountKind('claude', { five_hour: null, seven_day: win(40, 100), fable: null })
  assert.deepEqual(qLabels(cell), ['7d'])
})

it('Claude：方案名不畫在晶片上，點開才看到；Ultra 沒有 5h 只畫 7d、不畫 0%', async () => {
  const cell = await mountKind('claude', { five_hour: null, seven_day: win(40, 100), fable: null, plan: 'Ultra' })
  assert.ok(!cell.textContent?.includes('Ultra'), cell.textContent ?? '')
  assert.deepEqual(qLabels(cell), ['7d'])
  assert.deepEqual(qNums(cell), ['40%'], '不畫假的 0%')
  await click(cell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  assert.equal(pop.querySelector('.quota-plan')?.textContent, 'Ultra')
})

it('Claude：沒有方案時點開也不畫方案', async () => {
  const cell = await mountKind('claude', { five_hour: win(60, 2), seven_day: win(40, 100), fable: null })
  await click(cell.querySelector('.quota-bars-open')!)
  assert.equal(document.querySelector('.quota-pop .quota-plan'), null)
})

it('Claude popover：5h、7d、Fable 各自一列，沒有雙膠囊列', async () => {
  const cell = await mountKind('claude', { five_hour: win(60, 2), seven_day: win(40, 100), fable: win(80, 100) })
  await click(cell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  assert.deepEqual(names(pop, '.quota-pop-line:not(.limit-hit) > .quota-win'), ['5h', '7d', 'Fable'])
  assert.equal(pop.querySelector('.quota-pool-line'), null)
})

it('AGY：Gemini 5h／7d 兩列，Claude 區塊在右邊寫 Claude 一詞加它自己的 5h／7d', async () => {
  const cell = await mountKind('agy', {
    five_hour: win(12, 4),
    seven_day: win(98, 100),
    claude_gpt_five_hour: win(34, 4),
    claude_gpt_weekly: win(82, 100),
  })
  assert.deepEqual(qLabels(cell), ['5h', '7d', '5h', '7d'])
  assert.deepEqual(qNums(cell), ['12%', '98%', '34%', '82%'])
  assert.equal(cell.querySelector('.q-subhead .quota-identity')?.textContent, 'Claude')
  assert.equal(cell.querySelectorAll('.q-track').length, 4)
})

it('AGY popover：G 與 C 已開始時各自拆成 5h／7d 兩列，各顯示百分比與重置倒數', async () => {
  const cell = await mountKind('agy', {
    five_hour: win(12, 4),
    seven_day: win(98, 100),
    claude_gpt_five_hour: win(34, 4),
    claude_gpt_weekly: win(82, 100),
  })
  await click(cell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  const groups = [...pop.querySelectorAll<HTMLElement>('.quota-pool-group')]
  assert.deepEqual(groups.map((g) => g.querySelector('.quota-pool-lead:not(.ghost)')?.textContent), ['G', 'C'])
  assert.deepEqual(groups.map((g) => names(g, '.quota-pool-tag')), [['5h', '7d'], ['5h', '7d']])
  assert.deepEqual(groups.map((g) => names(g, '.quota-bar-pct')), [['12', '98'], ['34', '82']])
  assert.ok(groups.every((g) => [...g.querySelectorAll('.quota-reset')].every((r) => /\d/.test(r.textContent ?? ''))))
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

it('Claude 手機版：與桌機同格，Ultra 沒 5h 時畫 7d 與 F 兩列', async () => {
  await withPhone(async () => {
    const cell = await mountKind('claude', { five_hour: null, seven_day: win(11, 14), fable: win(60, 14), plan: 'Ultra' })
    assert.deepEqual(qLabels(cell), ['7d', 'F'])
    assert.deepEqual(qNums(cell), ['11%', '60%'])
    assert.equal(cell.querySelector('.quota-border-meter'), null)
    assert.equal(cell.querySelectorAll('.q-rows').length, 1, '同一欄兩列')
  })
})

it('Claude 手機版：Fable 用完時該列寫「用完」；有 5h 時三列分兩欄', async () => {
  await withPhone(async () => {
    const ultra = await mountKind('claude', { five_hour: null, seven_day: win(11, 14), fable: win(0, 14), plan: 'Ultra' })
    assert.deepEqual(qLabels(ultra), ['7d', 'F'])
    assert.match(ultra.querySelector('.q-usedup')?.textContent ?? '', /^用完 /)
    assert.deepEqual(qNums(ultra), ['11%'])
  })
  await unmountAll()
  await withPhone(async () => {
    const regular = await mountKind('claude', { five_hour: win(55, 2), seven_day: win(40, 50), fable: win(80, 60) })
    assert.deepEqual(qLabels(regular), ['5h', '7d', 'F'])
    assert.equal(regular.querySelectorAll('.q-rows').length, 2)
  })
})
