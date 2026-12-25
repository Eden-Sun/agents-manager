import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { QuotaStrip } from './QuotaStrip'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const HOUR_MS = 3600 * 1000
const WEEK_MS = 7 * 24 * HOUR_MS

interface Win {
  remaining: number
  inMs: number
}

function win({ remaining, inMs }: Win) {
  return {
    used_pct: 100 - remaining,
    low: remaining < 30,
    critical: remaining < 10,
    resets_at: new Date(Date.now() + inMs).toISOString(),
    observed_at: null,
  }
}

async function mountQuota(seven: Win, fable: Win | null = null, five: Win | null = null, limitHit = false) {
  resetStoreForTest()
  useStore.setState({
    quota: {
      claude: {
        five_hour: five ? win(five) : null,
        seven_day: win(seven),
        fable: fable ? win(fable) : null,
        reset_credits: null,
        limit_hit: limitHit ? { message: 'hit', until: null, at: new Date().toISOString(), bucket: 'seven_day' } : null,
        plan: null,
        updated_at: new Date().toISOString(),
        stale: false,
        host: 'local',
      },
    },
    identities: [],
  } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.claude') !== null, 'Claude 額度格畫出來')
  return document.querySelector<HTMLElement>('.quota-hp.claude')!
}

const mountWeek = (remaining: number, markPct: number) => mountQuota({ remaining, inMs: (WEEK_MS * markPct) / 100 })

const fillOf = (el: Element) => parseFloat(el.querySelector<HTMLElement>('.quota-bar-fill')!.style.width)
const zoomed = (el: Element) => el.querySelectorAll('.quota-bar-wrap.zoomed').length
const line = (el: Element) => el.querySelector('.quota-reset-line')

test('剩 3%：填色 30%、外框刻度條，沒有格子、黑針、×10', async () => {
  const cell = await mountWeek(3, 1.8)
  assert.equal(fillOf(cell), 30)
  assert.equal(zoomed(cell), 1)
  assert.equal(cell.querySelector('.quota-bar-end'), null)
  assert.equal(cell.querySelector('.quota-cells'), null)
  assert.equal(cell.querySelector('.quota-cell'), null)
  assert.equal(cell.querySelector('.quota-bar-mark'), null)
  assert.equal(cell.querySelector('.quota-bar-zoom'), null)
  assert.ok(!/×10/.test(cell.textContent ?? ''))
  assert.equal(cell.querySelector('.quota-bar-wrap')!.getAttribute('title'), '剩 3%（條的刻度是 0–10%）')
  assert.equal(cell.querySelector('.quota-bar-pct')!.textContent, '! 3%')
})

test('讀數 0 但沒撞限：填色 0、外框還在，百分比寫 <1%（used_pct 是整數，100 只代表剩不到 1%）', async () => {
  const cell = await mountWeek(0, 1.8)
  assert.equal(fillOf(cell), 0)
  assert.equal(zoomed(cell), 1)
  assert.equal(cell.querySelector('.quota-bar-pct')!.textContent, '! <1%')
})

test('讀數 0 而且 daemon 記到撞限：才真的寫 0%', async () => {
  const cell = await mountQuota({ remaining: 0, inMs: (WEEK_MS * 1.8) / 100 }, null, null, true)
  assert.equal(cell.querySelector('.quota-bar-pct')!.textContent, '0%')
})

test('剩 50%（≥3d）：普通條，標籤 7d，沒有外框，有黑針', async () => {
  const cell = await mountWeek(50, 60)
  assert.equal(zoomed(cell), 0)
  assert.equal(cell.querySelector('.quota-window-name')?.textContent, '7d')
  assert.equal(fillOf(cell), 50)
  assert.ok(Math.abs(parseFloat(cell.querySelector<HTMLElement>('.quota-bar-mark')!.style.left) - 60) < 0.1)
})

test('剩 8% 但刻度 60%（≥3d）：不畫刻度條（刻度要靠一比一的條看）', async () => {
  const cell = await mountWeek(8, 60)
  assert.equal(zoomed(cell), 0)
  assert.equal(fillOf(cell), 8)
})

test('7d 低於 3d（1.5d、剩 30%）：改標 3d，條與黑針都以 3d 為滿刻度，數字維持 30', async () => {
  const cell = await mountQuota({ remaining: 30, inMs: 36 * HOUR_MS })
  assert.equal(zoomed(cell), 0)
  assert.equal(cell.querySelector('.quota-window-name')?.textContent, '3d')
  assert.ok(Math.abs(fillOf(cell) - 70) < 0.1)
  assert.ok(Math.abs(parseFloat(cell.querySelector<HTMLElement>('.quota-bar-mark')!.style.left) - 50) < 0.1)
  assert.equal(cell.querySelector('.quota-bar-pct')?.textContent, '30')
  assert.equal(cell.querySelector('.quota-bar-wrap')?.getAttribute('title'), '剩 30%（條的刻度是 3d）')
})

test('7d 低於 3d 但剩量超過 3/7（2d、剩 60%）：填色頂到 100%，黑針照 3d 刻度，數字維持 60', async () => {
  const cell = await mountQuota({ remaining: 60, inMs: 48 * HOUR_MS })
  assert.equal(zoomed(cell), 0)
  assert.equal(cell.querySelector('.quota-window-name')?.textContent, '3d')
  assert.equal(fillOf(cell), 100)
  assert.ok(Math.abs(parseFloat(cell.querySelector<HTMLElement>('.quota-bar-mark')!.style.left) - (2 / 3) * 100) < 0.2)
  assert.equal(cell.querySelector('.quota-bar-pct')?.textContent, '60')
})

test('7d 低於 1d（12h、剩 12%）：改標 1d，條與黑針都以 1d 為滿刻度，popover 同步套用', async () => {
  const cell = await mountQuota({ remaining: 12, inMs: 12 * HOUR_MS })
  assert.equal(zoomed(cell), 0)
  assert.equal(cell.querySelector('.quota-window-name')?.textContent, '1d')
  assert.ok(Math.abs(fillOf(cell) - 84) < 0.1)
  assert.ok(Math.abs(parseFloat(cell.querySelector<HTMLElement>('.quota-bar-mark')!.style.left) - 50) < 0.1)
  assert.equal(cell.querySelector('.quota-bar-pct')?.textContent, '↓ 12')
  assert.equal(cell.querySelector('.quota-bar-wrap')?.getAttribute('title'), '剩 12%（條的刻度是 1d）')
  await click(cell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  assert.ok(pop.querySelector('.quota-win')?.textContent?.includes('1d'))
  assert.ok(Math.abs(fillOf(pop) - 84) < 0.1)
})

test('倒數模式的列：列內沒有倒數文字，只有條和百分比；倒數在底下一行', async () => {
  const cell = await mountWeek(3, 1.8)
  const row = cell.querySelector('.quota-bar-row')!
  assert.equal(row.querySelector('.quota-reset-at'), null)
  assert.deepEqual([...row.children].map((c) => (c.classList.contains('quota-bar-wrap') ? 'bar' : c.classList.contains('quota-bar-num') ? 'pct' : '?')), ['bar', 'pct'])
  assert.equal(cell.querySelectorAll('.quota-reset-at').length, 0)
  assert.match((line(cell)!.textContent ?? '').replace(/\u00a0/g, ' '), /^└ \d+h\d\d$/)
  assert.ok(!/重置/.test((line(cell)!.textContent ?? '').replace(/\u00a0/g, ' ')))
})

test('7d 與 F 同一刻重置：底下一行只寫一個時間，不寫「重置」', async () => {
  const cell = await mountQuota({ remaining: 3, inMs: 3 * HOUR_MS }, { remaining: 0, inMs: 3 * HOUR_MS + 30_000 })
  const lines = cell.querySelectorAll('.quota-reset-line')
  assert.equal(lines.length, 1)
  assert.match((lines[0]!.textContent ?? '').replace(/\u00a0/g, ' '), /^└ \d+h\d\d$/)
  assert.ok(!/重置|7d|F/.test((lines[0]!.textContent ?? '').replace(/\u00a0/g, ' ')))
  const rows = cell.querySelectorAll('.quota-bar-row')
  assert.equal(rows.length, 2)
  assert.deepEqual([...rows].map((r) => r.querySelector('.quota-bar-pct')!.textContent), ['! 3%', '! <1%'])
  assert.deepEqual([...rows].map((r) => fillOf(r)), [30, 0])
  for (const r of rows) assert.equal(r.querySelector('.quota-reset-at'), null)
})

test('7d 與 F 不同一刻重置（差 5 分鐘）：底下一行兩個時間分別標 7d、F', async () => {
  const cell = await mountQuota({ remaining: 3, inMs: 3 * HOUR_MS }, { remaining: 0, inMs: 3 * HOUR_MS + 5 * 60_000 })
  assert.equal(cell.querySelectorAll('.quota-reset-line').length, 1)
  assert.match((line(cell)!.textContent ?? '').replace(/\u00a0/g, ' '), /^└7d \d+h\d\d·F \d+h\d\d$/)
  assert.equal(cell.querySelectorAll('.quota-reset-at').length, 0)
})

test('沒有任何列在倒數：不出底下那一行', async () => {
  const cell = await mountWeek(50, 40)
  assert.equal(line(cell), null)
})

test('7d 在倒數、F 還有很多：底下一行只寫 7d 的時間', async () => {
  const cell = await mountQuota({ remaining: 3, inMs: 3 * HOUR_MS }, { remaining: 60, inMs: 3 * HOUR_MS })
  assert.match((line(cell)!.textContent ?? '').replace(/\u00a0/g, ' '), /^└ \d+h\d\d$/)
  assert.equal(cell.querySelectorAll('.quota-reset-line').length, 1)
})

test('popover 的低額度列用同一種條，不加底下那一行', async () => {
  const cell = await mountWeek(3, 1.8)
  await click(cell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  assert.equal(fillOf(pop), 30)
  assert.equal(zoomed(pop), 1)
  assert.equal(pop.querySelector('.quota-reset-line'), null)
  assert.ok(pop.querySelector('.quota-bar-pct')!.classList.contains('has-unit'), 'popover 的 CSS 會補 %，已帶 % 的不能再補一次')
  assert.equal(pop.querySelector('.quota-bar-zoom'), null)
})

test('5h 另一刻、7d 與 F 同一刻：F 不另寫時間（2026-10-16 使用者：跟 7d 一樣就不用）', async () => {
  const cell = await mountQuota(
    { remaining: 3, inMs: 51 * 60_000 },
    { remaining: 0, inMs: 51 * 60_000 },
    { remaining: 0, inMs: 81 * 60_000 },
  )
  assert.equal(cell.querySelectorAll('.quota-reset-line').length, 1)
  assert.match((line(cell)!.textContent ?? '').replace(/\u00a0/g, ' '), /^└5h \d+h\d\d·7d \d+h\d\d$/)
  assert.doesNotMatch((line(cell)!.textContent ?? '').replace(/\u00a0/g, ' '), /F/)
  assert.match(line(cell)!.getAttribute('title') ?? '', /F 還有/)
})

test('量表列都有記號槽：沒被擋也留位，被擋時槽裡是「限」', async () => {
  const open = await mountWeek(50, 60)
  const slots = [...open.querySelectorAll('.quota-limit-slot')]
  assert.ok(slots.length >= 1, '未被擋的列也有槽')
  assert.ok(slots.every((s) => s.querySelector('.quota-limit-mark') === null), '未被擋時槽是空的')
  const blocked = await mountQuota({ remaining: 0, inMs: (WEEK_MS * 1.8) / 100 }, null, null, true)
  const bSlots = [...blocked.querySelectorAll('.quota-limit-slot')]
  assert.ok(bSlots.some((s) => s.querySelector('.quota-limit-mark')?.textContent === '限'), '被擋的那列槽裡有「限」')
  assert.ok(bSlots.every((s) => s !== null))
})
