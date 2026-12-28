import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { QuotaStrip } from './QuotaStrip'
import { toKindQuota } from '../api/normalize'

const HOUR = 3600 * 1000
const at = (ms: number) => new Date(Date.now() + ms).toISOString()
const win = (used: number, resetsMs: number | null) => ({
  used_pct: used,
  resets_at: resetsMs === null ? null : at(resetsMs),
  observed_at: null,
})

async function mountWith(quota: Record<string, unknown>) {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await act(async () => {
    useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
    useStore.setState((s) => ({ quota: { ...s.quota, ...quota } }) as never)
  })
  await mount(<QuotaStrip />)
}

const agyQuota = (over: Record<string, unknown>) => ({
  five_hour: win(43, 3 * HOUR),
  seven_day: win(82, 44 * HOUR),
  fable: null,
  argon_weekly: null,
  claude_gpt_five_hour: win(12, 4 * HOUR),
  claude_gpt_weekly: win(8, 12 * HOUR),
  reset_credits: null,
  limit_hit: null,
  plan: null,
  updated_at: at(0),
  source: 'agy-usage',
  account: null,
  host: 'local',
  stale: false,
  ...over,
})

async function openPop(cellSel: string) {
  const cell = document.querySelector<HTMLElement>(cellSel)!
  await until(() => cell !== null, '格子畫出來')
  await click(cell.querySelector('.quota-bars-open') as HTMLElement)
  await until(() => document.querySelector('.quota-pop') !== null, '面板打開')
  return document.querySelector('.quota-pop')!
}

function poolLine(pop: Element, group: string, tag: string) {
  return [...pop.querySelectorAll('.quota-pool-win')].find((l) =>
    l.querySelector('.quota-pool-tag')?.textContent === tag && l.querySelector('.quota-pool-lead')?.textContent === group,
  ) ?? [...pop.querySelectorAll('.quota-pool-win')].find((l) => l.querySelector('.quota-pool-tag')?.textContent === tag)
}

function popWindowLine(pop: Element, winLabel: string) {
  return [...pop.querySelectorAll('.quota-pop-line:not(.quota-pool-win)')].find((l) => l.querySelector('.quota-win')?.textContent?.includes(winLabel))
}

before(setupDom)
afterEach(async () => {
  await unmountAll()
  localStorage.clear()
  resetStoreForTest()
})
after(async () => {
  resetStoreForTest()
  await teardownDom()
})
virtualMockTime()

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

it('agy G 週窗被點名撞限：面板 0%、倒數一行、沒有第二行用完，格子 aria 也寫 0%', async () => {
  const resets = at(39 * 60_000)
  await mountWith({
    agy: agyQuota({
      seven_day: { used_pct: 98.78, resets_at: resets, observed_at: null },
      limit_hit: { message: 'gemini weekly quota reached', bucket: 'gemini_weekly', until: new Date(Date.parse(resets) + 500).toISOString(), at: at(0) },
    }),
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  await until(() => cell.querySelector('.quota-bars-open') !== null, 'agy 格')
  assert.match(cell.querySelector('.quota-bars-open')?.getAttribute('aria-label') ?? '', /7 天剩餘 0%/, '格子 aria 的 7d 是 0%')
  const pop = await openPop('.quota-hp.agy')
  const line = poolLine(pop, 'G', '7d')!
  assert.equal(line.querySelector('.quota-bar-pct')?.textContent?.trim(), '0')
  assert.equal(line.querySelectorAll('.quota-blocked-note').length, 0)
  assert.match(line.querySelector('.quota-reset')?.textContent ?? '', /\d+ 分/, '倒數來自重置時刻')
  assert.equal(pop.querySelectorAll('.quota-pop-line.limit-hit').length, 0, '撞限明細行不再重複同一時間')
  assert.match(line.querySelector('.quota-reset')?.getAttribute('title') ?? '', /gemini weekly quota reached/, 'CLI 原文併進該列 ↻ 的重置時刻 tooltip')
})

it('agy C 池週窗被點名撞限：面板 0%、沒有第二行', async () => {
  await mountWith({
    agy: agyQuota({
      claude_gpt_weekly: win(98, 2 * HOUR),
      limit_hit: { message: 'hit', bucket: 'claude_gpt_weekly', until: at(2 * HOUR), at: at(0) },
    }),
  })
  const pop = await openPop('.quota-hp.agy')
  const line = poolLine(pop, 'C', '7d')!
  assert.equal(line.querySelector('.quota-bar-pct')?.textContent?.trim(), '0')
  assert.equal(line.querySelectorAll('.quota-blocked-note').length, 0)
})

it('Claude 7d 被點名撞限：PopWindow 顯示 0%、沒有用完行', async () => {
  await mountWith({
    claude: {
      five_hour: win(18, 2 * HOUR),
      seven_day: win(98.78, 39 * 60_000),
      fable: null,
      reset_credits: null,
      limit_hit: { message: 'hit', bucket: 'seven_day', until: at(39 * 60_000), at: at(0) },
      plan: null,
      updated_at: at(0),
      stale: false,
      host: 'local',
    },
  })
  const pop = await openPop('.quota-hp.claude')
  const line = popWindowLine(pop, '7d')!
  assert.equal(line.querySelector('.quota-bar-pct')?.textContent?.trim(), '0')
  assert.equal(line.querySelectorAll('.quota-blocked-note').length, 0)
  assert.match(line.querySelector('.quota-reset')?.textContent ?? '', /\d+ 分/, '倒數一行')
})

it('until 已過：百分比與用完標記照舊', async () => {
  await mountWith({
    claude: {
      five_hour: win(18, 2 * HOUR),
      seven_day: win(60, 120 * HOUR),
      fable: null,
      reset_credits: null,
      limit_hit: { message: 'hit', bucket: 'seven_day', until: at(-HOUR), at: at(-2 * HOUR) },
      plan: null,
      updated_at: at(0),
      stale: false,
      host: 'local',
    },
  })
  const pop = await openPop('.quota-hp.claude')
  const line = popWindowLine(pop, '7d')!
  assert.equal(line.querySelector('.quota-bar-pct')?.textContent?.trim(), '40')
  assert.equal(line.querySelector('.quota-blocked-note')?.textContent, '0%')
})

it('沒有 resets_at 時：倒數與重置時刻 tooltip 用 until，單一倒數', async () => {
  await mountWith({
    claude: {
      five_hour: win(18, 2 * HOUR),
      seven_day: win(98, null),
      fable: null,
      reset_credits: null,
      limit_hit: { message: 'hit', bucket: 'seven_day', until: at(2 * HOUR), at: at(0) },
      plan: null,
      updated_at: at(0),
      stale: false,
      host: 'local',
    },
  })
  const pop = await openPop('.quota-hp.claude')
  const line = popWindowLine(pop, '7d')!
  assert.equal(line.querySelector('.quota-bar-pct')?.textContent?.trim(), '0')
  assert.equal(line.querySelectorAll('.quota-blocked-note').length, 0)
  assert.match(line.querySelector('.quota-reset')?.textContent ?? '', /2 小時/, '倒數來自 until 不是 —')
  assert.match(line.querySelector('.quota-reset')?.getAttribute('title') ?? '', /重置時刻/, 'tooltip 寫重置時刻')
})

it('until 與重置時刻不同：列上倒數用 until', async () => {
  await mountWith({
    claude: {
      five_hour: win(18, 2 * HOUR),
      seven_day: win(98, 5 * HOUR),
      fable: null,
      reset_credits: null,
      limit_hit: { message: 'hit', bucket: 'seven_day', until: at(2 * HOUR), at: at(0) },
      plan: null,
      updated_at: at(0),
      stale: false,
      host: 'local',
    },
  })
  const pop = await openPop('.quota-hp.claude')
  const line = popWindowLine(pop, '7d')!
  assert.match(line.querySelector('.quota-reset')?.textContent ?? '', /2 小時/, '倒數用 until 不用重置時刻的 5 小時')
  assert.equal(line.querySelectorAll('.quota-blocked-note').length, 0)
})

it('整帳號撞限（無 bucket）：百分比、用完行與撞限明細行照舊', async () => {
  await mountWith({
    claude: {
      five_hour: win(18, 2 * HOUR),
      seven_day: win(60, 120 * HOUR),
      fable: null,
      reset_credits: null,
      limit_hit: { message: 'account quota reached', bucket: null, until: at(2 * HOUR), at: at(0) },
      plan: null,
      updated_at: at(0),
      stale: false,
      host: 'local',
    },
  })
  const pop = await openPop('.quota-hp.claude')
  const line = popWindowLine(pop, '7d')!
  assert.equal(line.querySelector('.quota-bar-pct')?.textContent?.trim(), '40', '無 bucket 不歸零')
  assert.match(line.querySelector('.quota-blocked-note')?.textContent ?? '', /^0% ↻/, '0% ↻ 行照舊')
  assert.equal(pop.querySelectorAll('.quota-pop-line.limit-hit').length, 1, '整帳號撞限仍畫明細行')
})

it('被點名的窗缺讀數（沒有列）：撞限明細行照舊', async () => {
  await mountWith({
    claude: {
      five_hour: win(18, 2 * HOUR),
      seven_day: null,
      fable: null,
      reset_credits: null,
      limit_hit: { message: 'seven day quota reached', bucket: 'seven_day', until: at(2 * HOUR), at: at(0) },
      plan: null,
      updated_at: at(0),
      stale: false,
      host: 'local',
    },
  })
  const pop = await openPop('.quota-hp.claude')
  const row = pop.querySelector('.quota-pop-row')!
  const sevenLines = [...row.querySelectorAll('.quota-pop-line:not(.quota-pool-win)')].filter((l) => l.querySelector('.quota-win')?.textContent?.includes('7d'))
  assert.equal(sevenLines.length, 0, '缺讀數的窗在這列沒有列')
  assert.equal(row.querySelectorAll('.quota-pop-line.limit-hit').length, 1, '被點名的窗沒有列時，明細行留下來告知撞限')
})

it('codex 無 bucket 撞限經 normalize 分到五小時窗：列只五小時用完、七天照常，彈出層一致', async () => {
  const untilIso = at(3 * HOUR + 20 * 60_000)
  const raw = {
    five_hour: { used_pct: 100, resets_at: new Date(Date.parse(untilIso) + 59_000).toISOString(), observed_at: null, low: false, critical: false },
    seven_day: { used_pct: 16, resets_at: at(7 * 24 * HOUR), observed_at: null, low: false, critical: false },
    fable: null,
    reset_credits: null,
    limit_hit: { message: 'codex limit reached', bucket: null, until: untilIso, at: at(0) },
    plan: 'plus',
    updated_at: at(0),
    stale: false,
    host: 'local',
  }
  const quota = toKindQuota(raw, 'codex')
  assert.equal(quota?.limit_hit?.bucket, 'five_hour', 'normalize 已把無 bucket 撞限分到五小時窗')
  await mountWith({ codex: quota })
  const cell = document.querySelector<HTMLElement>('.quota-hp.codex')!
  await until(() => cell.querySelector('.quota-bars-open') !== null, 'codex 格')
  const rows = [...cell.querySelectorAll('.q-row')]
  assert.equal(rows[0].querySelector('.q-win')?.textContent?.trim(), '5h')
  assert.match(rows[0].querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/, '列：五小時 0% ↻')
  assert.equal(rows[1].querySelectorAll('.q-usedup').length, 0, '列：七天窗沒有用完字樣')
  assert.equal(rows[1].querySelector('.q-num')?.textContent?.trim(), '84%', '列：七天窗照常 84%')
  const pop = await openPop('.quota-hp.codex')
  const five = popWindowLine(pop, '5h')!
  const seven = popWindowLine(pop, '7d')!
  assert.equal(five.querySelector('.quota-bar-pct')?.textContent?.trim(), '0', '彈出層：五小時 0%')
  assert.equal(five.querySelectorAll('.quota-blocked-note').length, 0, '彈出層：五小時沒有第二行用完')
  assert.equal(seven.querySelector('.quota-bar-pct')?.textContent?.trim(), '84', '彈出層：七天窗 84%')
  assert.equal(seven.querySelectorAll('.quota-blocked-note').length, 0, '彈出層：七天窗沒有用完行')
  assert.match(seven.querySelector('.quota-reset')?.textContent ?? '', /天/, '彈出層：七天窗倒數是自己的重置時刻')
  assert.equal(pop.querySelectorAll('.quota-pop-line.limit-hit').length, 0, '彈出層：撞限明細行不再出現')
})
