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

it('Claude：維持三條獨立單條 5h／7d／F，不合併', async () => {
  const cell = await mountKind('claude', { five_hour: win(60, 2), seven_day: win(40, 100), fable: win(80, 100) })
  assert.deepEqual(names(cell, '.quota-window-name'), ['5h', '7d', 'F'])
  assert.equal(cell.querySelectorAll('.quota-bar').length, 3)
  assert.equal(cell.querySelector('.quota-pool-rail'), null, 'Claude 不畫雙膠囊')
})

it('Claude：沒有 Fable 時只剩 5h 與 7d 兩條', async () => {
  const cell = await mountKind('claude', { five_hour: win(60, 2), seven_day: win(40, 100), fable: null })
  assert.deepEqual(names(cell, '.quota-window-name'), ['5h', '7d'])
})

it('Claude：沒有 5h 讀數時只畫 7d 單條', async () => {
  const cell = await mountKind('claude', { five_hour: null, seven_day: win(40, 100), fable: null })
  assert.deepEqual(names(cell, '.quota-window-name'), ['7d'])
})

it('Claude：方案名不畫在晶片上，點開才看到；Ultra 沒有 5h 只畫 7d、不畫 0%', async () => {
  const cell = await mountKind('claude', { five_hour: null, seven_day: win(40, 100), fable: null, plan: 'Ultra' })
  assert.ok(!cell.textContent?.includes('Ultra'), cell.textContent ?? '')
  assert.deepEqual(names(cell, '.quota-window-name'), ['7d'])
  assert.ok(!cell.textContent?.includes('0%'), cell.textContent ?? '')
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

it('AGY：Gemini 5h／7d 合併成 G 雙膠囊，Claude/GPT 另起 C 雙膠囊，共 2 列', async () => {
  const cell = await mountKind('agy', {
    five_hour: win(12, 4),
    seven_day: win(98, 100),
    claude_gpt_five_hour: win(34, 4),
    claude_gpt_weekly: win(82, 100),
  })
  assert.deepEqual(names(cell, '.quota-window-name'), ['G', 'C'])
  const [g, c] = [...cell.querySelectorAll<HTMLElement>('.quota-window')]
  assert.deepEqual(names(g, '.quota-pool-num'), ['↓ 12', '98'], 'G 上 5h、下 7d')
  assert.deepEqual(names(c, '.quota-pool-num'), ['34', '82'], 'C 上 5h、下 7d')
  assert.equal(g.querySelectorAll('.quota-pool-half').length, 2)
  assert.equal(c.querySelectorAll('.quota-pool-half').length, 2)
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
  assert.deepEqual(groups.map((g) => names(g, '.quota-bar-pct')), [['↓ 12', '98'], ['34', '82']])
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

it('Claude 手機版：Ultra 沒有 5h 但有 Fable 時，底部仍畫兩條（上 F、下 7D）', async () => {
  await withPhone(async () => {
    const cell = await mountKind('claude', { five_hour: null, seven_day: win(11, 14), fable: win(60, 14), plan: 'Ultra' })
    const meters = [...cell.querySelectorAll<HTMLElement>('.quota-border-meter')]
    assert.equal(meters.length, 2)
    assert.match(meters[0].getAttribute('aria-label') ?? '', /F/)
    assert.equal(meters[0].getAttribute('aria-valuenow'), '60')
    assert.match(meters[1].getAttribute('aria-label') ?? '', /7D/)
    assert.equal(meters[1].getAttribute('aria-valuenow'), '11')
  })
})

it('Claude 手機版：Ultra 的 Fable 用完（0% critical）時上條仍保留且標 critical；有 5h 時維持 5H＋7D', async () => {
  await withPhone(async () => {
    const ultra = await mountKind('claude', { five_hour: null, seven_day: win(11, 14), fable: win(0, 14), plan: 'Ultra' })
    const ultraTop = ultra.querySelector<HTMLElement>('.quota-border-meter.top')
    assert.ok(ultraTop)
    assert.match(ultraTop.getAttribute('aria-label') ?? '', /F/)
    assert.equal(ultraTop.getAttribute('aria-valuenow'), '0')
    assert.ok(ultraTop.classList.contains('critical'))
  })
  await unmountAll()
  await withPhone(async () => {
    const regular = await mountKind('claude', { five_hour: win(55, 2), seven_day: win(40, 50), fable: win(80, 60) })
    const meters = [...regular.querySelectorAll<HTMLElement>('.quota-border-meter')]
    assert.equal(meters.length, 2)
    assert.match(meters[0].getAttribute('aria-label') ?? '', /5H/)
    assert.match(meters[1].getAttribute('aria-label') ?? '', /7D/)
  })
})
