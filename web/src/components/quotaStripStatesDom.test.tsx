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
const nowIso = (msFromNow: number) => new Date(Date.now() + msFromNow).toISOString()

interface Hit {
  bucket: string | null
  untilInMs: number | null
}

async function mountClaude(opts: { fiveUsed?: number; sevenUsed: number; hit?: Hit | null; stale?: boolean; updatedAt?: string }) {
  resetStoreForTest()
  const updatedAt = opts.updatedAt ?? nowIso(0)
  const win = (used: number | undefined, inMs: number) => used === undefined ? null : {
    used_pct: used,
    low: used > 70,
    critical: used > 90,
    resets_at: nowIso(inMs),
    observed_at: updatedAt,
  }
  useStore.setState({
    quota: {
      claude: {
        five_hour: win(opts.fiveUsed, 2.4 * HOUR_MS),
        seven_day: win(opts.sevenUsed, 120 * HOUR_MS),
        fable: null,
        reset_credits: null,
        limit_hit: opts.hit ? { message: 'hit', until: opts.hit.untilInMs === null ? null : nowIso(opts.hit.untilInMs), at: nowIso(0), bucket: opts.hit.bucket } : null,
        plan: null,
        updated_at: updatedAt,
        stale: opts.stale ?? false,
        host: 'local',
      },
    },
    identities: [],
  } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.claude') !== null, 'Claude 格畫出來')
  return document.querySelector<HTMLElement>('.quota-hp.claude')!
}

function rowByLabel(cell: Element, label: string) {
  return [...cell.querySelectorAll('.q-row')].find((r) => r.querySelector('.q-win')?.textContent?.startsWith(label))
}

async function openMenu(cell: Element) {
  await click(cell.querySelector('.quota-bars-open') as HTMLElement)
  await until(() => document.querySelector('.quota-pop') !== null, '面板打開')
  return document.querySelector('.quota-pop-row')!
}

function popLine(row: Element, win: string) {
  return [...row.querySelectorAll('.quota-pop-line')].find((l) => l.querySelector('.quota-win')?.textContent?.includes(win))
}

test('item1: opus 撞限不讓 7d 列變「用完」，照常顯示條與百分比；aria 與面板寫 Opus 用完', async () => {
  const cell = await mountClaude({ fiveUsed: 18, sevenUsed: 60, hit: { bucket: 'opus', untilInMs: 26 * HOUR_MS } })
  const row = rowByLabel(cell, '7d')!
  assert.equal(row.querySelector('.q-num')?.textContent, '40%', '7d 照常顯示百分比')
  assert.ok(row.querySelector('.q-track em'), '7d 照常畫條')
  assert.equal(row.querySelector('.q-usedup'), null, '7d 列沒有「用完」改寫')
  const aria = cell.querySelector('.quota-bars-open')?.getAttribute('aria-label') ?? ''
  assert.match(aria, /Opus 用完/, 'aria-label 寫 Opus 用完')
  assert.match(aria, /重置/, 'aria-label 帶重置時刻')
  const popRow = await openMenu(cell)
  const line = popLine(popRow, '7d')!
  assert.match(line.querySelector('.quota-blocked-note')?.textContent ?? '', /^Opus 0% ↻/, '面板 7d 列標 Opus 0% ↻')
  assert.equal(line.querySelector('.quota-bar-pct')?.textContent?.trim(), '40', '面板 7d 數字照常是剩餘百分比')
})

test('item2: 無 bucket 撞限，兩列「用完」時間都用 limit_hit.until，不用各窗重置', async () => {
  const cell = await mountClaude({ fiveUsed: 63, sevenUsed: 12, hit: { bucket: null, untilInMs: 2 * HOUR_MS } })
  for (const label of ['5h', '7d']) {
    const used = rowByLabel(cell, label)?.querySelector('.q-usedup')
    assert.match(used?.textContent ?? '', /^0% ↻2h/, `${label} 列用完時間來自 until`)
    assert.ok(!(used?.textContent ?? '').includes('天'), `${label} 列沒有窗重置的天數`)
  }
  const popRow = await openMenu(cell)
  for (const win of ['5h', '7d']) {
    const note = popLine(popRow, win)?.querySelector('.quota-blocked-note')?.textContent ?? ''
    assert.match(note, /^0% ↻/, `${win} 面板列有被擋標記`)
    assert.match(note, /2 小時/, `${win} 面板標記時間來自 until`)
  }
})

test('item2: 有 bucket 撞限只擋自己那列，時間用 until；另一列照常', async () => {
  const cell = await mountClaude({ fiveUsed: 63, sevenUsed: 12, hit: { bucket: 'seven_day', untilInMs: 5 * HOUR_MS } })
  assert.match(rowByLabel(cell, '7d')?.querySelector('.q-usedup')?.textContent ?? '', /^0% ↻5h/, '7d 列用完時間來自 until')
  assert.equal(rowByLabel(cell, '5h')?.querySelector('.q-usedup'), null, '5h 列不受影響')
  assert.equal(rowByLabel(cell, '5h')?.querySelector('.q-num')?.textContent, '37%')
  const popRow = await openMenu(cell)
  assert.equal(popLine(popRow, '7d')?.querySelector('.quota-bar-pct')?.textContent?.trim(), '0', '面板 7d 被點名撞限顯示 0%（規則：hitZeroWindow）')
  assert.equal(popLine(popRow, '7d')?.querySelectorAll('.quota-blocked-note').length, 0, '面板 7d 不再多一行用完標記')
  assert.equal(popLine(popRow, '5h')?.querySelector('.quota-blocked-note'), null, '面板 5h 列沒有標記')
})

test('item3: 顏色跟顯示的整數走，5.4 顯示 5 就是紅（列與面板一致）', async () => {
  const crit = await mountClaude({ sevenUsed: 94.6 })
  const critRow = rowByLabel(crit, '7d')!
  assert.equal(critRow.querySelector('.q-num')?.textContent, '5%')
  assert.equal(critRow.classList.contains('bad'), true, '顯示 5 的列是紅色')
  const popRow = await openMenu(crit)
  assert.equal(popLine(popRow, '7d')?.querySelector('.quota-bar-pct')?.classList.contains('crit'), true, '面板數字同樣是紅色')
})

test('item3: 30.4 顯示 30 就是琥珀色', async () => {
  const low = await mountClaude({ sevenUsed: 69.6 })
  const lowRow = rowByLabel(low, '7d')!
  assert.equal(lowRow.querySelector('.q-num')?.textContent, '30%')
  assert.equal(lowRow.classList.contains('low'), true, '顯示 30 的列是琥珀色')
})

test('item4: 剩 0.3% 且無撞限，列顯示 <1% 與最小條，不寫「用完」', async () => {
  const cell = await mountClaude({ fiveUsed: 99.7, sevenUsed: 30 })
  const row = rowByLabel(cell, '5h')!
  assert.equal(row.querySelector('.q-num')?.textContent, '<1%')
  assert.equal(row.querySelector('.q-usedup'), null)
  assert.equal(row.querySelector<HTMLElement>('.q-track em')?.style.width, '3%')
})

test('item6: 過期資料時格按鈕 aria-label 寫上次讀數與多久前，黃點不被讀出', async () => {
  const cell = await mountClaude({ fiveUsed: 18, sevenUsed: 60, stale: true, updatedAt: nowIso(-6 * HOUR_MS) })
  const aria = cell.querySelector('.quota-bars-open')?.getAttribute('aria-label') ?? ''
  assert.match(aria, /上次讀數/, 'aria-label 說資料是沿用的')
  assert.match(aria, /6 小時前/, 'aria-label 說多久前')
  assert.equal(cell.querySelector('.q-stale-dot')?.getAttribute('aria-hidden'), 'true', '黃點 aria-hidden')
})

const barOf = (row: Element, win: string) => popLine(row, win)!.querySelector('.quota-bar')!
const pctOf = (row: Element, win: string) => popLine(row, win)!.querySelector('.quota-bar-pct')?.textContent
const fillIn = (row: Element, win: string) => barOf(row, win).querySelector<HTMLElement>('.quota-bar-fill')!.style.width

test('剩 0.3%：面板跟額度列一樣寫 <1、紅色、最小條、紅色底軌', async () => {
  const cell = await mountClaude({ fiveUsed: 99.7, sevenUsed: 30 })
  assert.equal(rowByLabel(cell, '5h')!.classList.contains('bad'), true)
  const pop = await openMenu(cell)
  assert.equal(pctOf(pop, '5h'), '<1')
  assert.equal(fillIn(pop, '5h'), '3%')
  assert.ok(barOf(pop, '5h').classList.contains('crit'))
  assert.ok(barOf(pop, '5h').classList.contains('tint'))
  assert.ok(!barOf(pop, '7d').classList.contains('tint'))
})

test('剩 0：額度列寫「用完」，面板寫 0、沒有填色也沒有紅色底軌', async () => {
  const cell = await mountClaude({ fiveUsed: 100, sevenUsed: 30 })
  assert.match(rowByLabel(cell, '5h')!.querySelector('.q-usedup')?.textContent ?? '', /^0%/)
  const pop = await openMenu(cell)
  assert.equal(pctOf(pop, '5h'), '0')
  assert.equal(fillIn(pop, '5h'), '0%')
  assert.ok(!barOf(pop, '5h').classList.contains('tint'))
})

for (const [name, untilInMs] of [['沒有 until', null], ['until 已過', -HOUR_MS]] as const) {
  test(`撞限${name}：列與面板只寫「用完」，不借窗口的重置時間`, async () => {
    const cell = await mountClaude({ fiveUsed: 63, sevenUsed: 100, hit: { bucket: null, untilInMs } })
    for (const label of ['5h', '7d']) assert.equal(rowByLabel(cell, label)?.querySelector('.q-usedup')?.textContent, '0%')
    const pop = await openMenu(cell)
    for (const win of ['5h', '7d']) assert.equal(popLine(pop, win)?.querySelector('.quota-blocked-note')?.textContent, '0%')
  })
}

test('剩 0 且沒有撞限：仍寫窗口自己的重置時間', async () => {
  const cell = await mountClaude({ fiveUsed: 100, sevenUsed: 30 })
  assert.match(rowByLabel(cell, '5h')!.querySelector('.q-usedup')!.textContent!, /^0% ↻2h/)
})
