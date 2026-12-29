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

const fillOf = (el: Element) => parseFloat(el.querySelector<HTMLElement>('.q-track em')!.style.width)
const rowNum = (el: Element) => el.querySelector('.q-num')?.textContent
const rowLabel = (el: Element) => el.querySelector('.q-win')?.firstChild?.textContent

test('方案 A：剩 3% 且不到 1 天，標籤改 1d、條按 1d 刻度填 21%，顏色與數字仍照真實 3%、無 ×10 記號', async () => {
  const cell = await mountWeek(3, 1.8)
  assert.equal(fillOf(cell), 21)
  assert.equal(rowNum(cell), '3%')
  assert.equal(rowLabel(cell), '1d')
  assert.equal(cell.querySelector('.q-row.bad') !== null, true, '5% 以下紅')
  assert.ok(!/×10|!|↓/.test(cell.querySelector('.q-row')?.textContent ?? ''))
})

test('剩 12% 且不到 1 天：標籤改 1d，填色 84%，顏色與數字仍照 12%', async () => {
  const cell = await mountWeek(12, 7)
  assert.equal(fillOf(cell), 84)
  assert.equal(rowNum(cell), '12%')
  assert.equal(rowLabel(cell), '1d')
  assert.equal(cell.querySelector('.q-row.low') !== null, true, '30% 以下琥珀')
})

test('讀數 0：該列改寫「用完 <時間>」，不畫條、不寫數字', async () => {
  const cell = await mountWeek(0, 1.8)
  const used = cell.querySelector('.q-usedup')
  assert.ok(used, '有「用完」文字')
  assert.match(used.textContent ?? '', /^0% ↻\d+h\d+m$/)
  assert.equal(cell.querySelector('.q-num'), null)
  assert.equal(cell.querySelector('.q-track em'), null)
})

test('撞限：被擋的那窗改寫「用完 <時間>」，旁邊數字不留', async () => {
  const cell = await mountQuota({ remaining: 50, inMs: WEEK_MS / 2 }, null, null, true)
  const used = cell.querySelector('.q-usedup')
  assert.ok(used, '被擋的 7d 改寫「用完」')
  assert.equal(used.textContent, '0%', '撞限沒有 until：不借窗口重置時間')
  assert.equal(cell.querySelector('.q-num'), null)
})

test('剩 100%：數字照寫 100%，填滿條', async () => {
  const cell = await mountWeek(100, 90)
  assert.equal(rowNum(cell), '100%')
  assert.equal(fillOf(cell), 100)
})

test('沒有倒數行、沒有格子邊框量表', async () => {
  const cell = await mountWeek(3, 1.8)
  assert.equal(cell.querySelector('.quota-reset-line'), null)
  assert.equal(cell.querySelector('.quota-border-meter'), null)
  assert.equal(cell.classList.contains('quota-blocked'), false)
})

test('方案 A：額度列沒有勾選框，標記已用盡只在點開的面板', async () => {
  const cell = await mountWeek(50, 50)
  assert.equal(document.querySelector('.quota-strip input'), null, '額度列不放 checkbox')
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開')
  assert.ok(document.querySelector('.quota-pop input[type=checkbox]'), '面板裡有標記已用盡開關')
})

test('popover 的條不縮放：真實 3%、7d 刻度，無 ×10 縮放標記', async () => {
  const cell = await mountWeek(3, 1.8)
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開')
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  assert.equal(pop.querySelector('.quota-bar-wrap.zoomed'), null)
  const fill = pop.querySelector<HTMLElement>('.quota-bar-fill')!
  assert.equal(parseFloat(fill.style.width), 3)
  assert.match(pop.querySelector('.quota-pop-line .quota-win')?.textContent ?? '', /7d/)
})
