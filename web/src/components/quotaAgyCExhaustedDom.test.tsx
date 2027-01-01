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
const poolNames = () => {
  const names: string[] = []
  if (cell().querySelector('.q-cell-body .q-rows .q-row')) names.push('G')
  if (cell().querySelector('.q-claude, .q-claude-out')) names.push('C')
  return names
}
const stripHasInput = () => cell().querySelector('input') !== null
async function markCExhaustedViaPop() {
  await click(cell().querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const t = document.querySelector<HTMLInputElement>('.quota-pop input[aria-label^="標記 C"]')!
  assert.ok(t, 'popover 有 C 池開關')
  await click(t)
}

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

it('面板勾 C：只隱藏 C 小卡，G 照常，基準存 C 池 7d 剩餘；額度列本身沒有勾選框', async () => {
  await mountAgy()
  assert.deepEqual(poolNames(), ['G', 'C'])
  assert.equal(stripHasInput(), false, '額度列不放勾選框')
  await markCExhaustedViaPop()
  await until(() => C_KEY in disk(), 'C 池已用盡寫進 localStorage')
  assert.equal(disk()[C_KEY], 5, '基準＝標記當下 C 池 7d 剩餘 5%')
  await until(() => poolNames().length === 1, 'C 小卡從條上消失')
  assert.deepEqual(poolNames(), ['G'])
  assert.equal(document.querySelector('.quota-hp.exhausted-mini.agy'), null, '整格 AGY 沒有縮成小符號')
})

it('popover 解除 C：C 小卡回來', async () => {
  await mountAgy()
  await markCExhaustedViaPop()
  await until(() => poolNames().length === 1, 'C 先隱藏')
  assert.equal(stripHasInput(), false, '額度列不放勾選框')
  const popCToggle = document.querySelector<HTMLInputElement>('.quota-pop input[aria-label^="解除 C"]')!
  assert.ok(popCToggle, 'popover 有 C 池開關')
  assert.match(document.querySelector('.quota-pop')!.textContent ?? '', /C 已用盡/)
  await click(popCToggle)
  await until(() => !(C_KEY in disk()), '解除後 localStorage 拿掉 C 鍵')
  await click(cell().querySelector('.quota-bars-open')!)
  await until(() => poolNames().length === 2, 'C 小卡回到條上')
  assert.deepEqual(poolNames(), ['G', 'C'])
})

it('C 池 7d 剩餘增加（重置）後自動解除，C 小卡重新出現', async () => {
  await mountAgy()
  await markCExhaustedViaPop()
  await until(() => poolNames().length === 1, 'C 先隱藏')
  await act(async () => {
    useStore.setState((s) => ({ quota: { ...s.quota, agy: { ...s.quota.agy, claude_gpt_weekly: quotaWindow(80, 100) } } }) as never)
  })
  await until(() => poolNames().length === 2, 'C 池重置後自動重新出現')
  assert.equal(C_KEY in disk(), false, '自動解除後 localStorage 也拿掉')
})

const ACCOUNT_KEY = 'local|agy|'

const agyPopRow = () =>
  [...document.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!

const noteIn = (row: HTMLElement, text: string) =>
  [...row.querySelectorAll<HTMLElement>('.quota-disable-note')].find((n) => n.textContent?.trim() === text)!

async function openAgyPop() {
  await click(cell().querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  return agyPopRow()
}

it('點 C 開關的文字：只切 C，不切整格', async () => {
  await mountAgy()
  const row = await openAgyPop()
  const note = noteIn(row, '標記 C 已用盡')
  assert.ok(note, 'C 開關文字在')
  await click(note)
  await until(() => C_KEY in disk(), 'C 已用盡寫進 localStorage')
  assert.equal(disk()[C_KEY], 5)
  assert.equal(ACCOUNT_KEY in disk(), false, '整格不該被標記已用盡')
})

it('點整格開關的文字：只切整格，不切 C', async () => {
  await mountAgy()
  const row = await openAgyPop()
  const note = noteIn(row, '標記已用盡')
  assert.ok(note, '整格開關文字在')
  await click(note)
  await until(() => ACCOUNT_KEY in disk(), '整格已用盡寫進 localStorage')
  assert.equal(C_KEY in disk(), false, 'C 不該被標記已用盡')
})

it('AGY 列點空白與明細行：什麼都不切', async () => {
  await mountAgy()
  const row = await openAgyPop()
  await click(row.querySelector('.quota-pop-head')!)
  await click(row.querySelector('.quota-name')!)
  await click(row.querySelector('.quota-pop-line')!)
  await act(async () => {
    await new Promise((r) => setTimeout(r, 50))
  })
  assert.deepEqual(disk(), {}, '兩個開關都不該被切')
})

it('claude 列點列空白與標題不切已用盡，只有點勾選框或其標籤才切', async () => {
  await mountAgy()
  await until(() => document.querySelector('.quota-hp.claude') !== null, 'claude 格')
  await click(document.querySelector('.quota-hp.claude .quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const row = [...document.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.claude'))!
  assert.ok(row, 'claude 列在 popover')
  await click(row.querySelector('.quota-name')!)
  await click(row.querySelector('.quota-pop-line')!)
  await act(async () => {
    await new Promise((r) => setTimeout(r, 50))
  })
  assert.deepEqual(disk(), {}, '點列空白與名稱不會誤觸已用盡')
  await click(row.querySelector('.quota-disable-note')!)
  await until(() => Object.keys(disk()).some((k) => k.startsWith('local|claude|')), '點標籤才切換已用盡')
})

it('popover AGY 標頭只放整格開關，C 池開關移至 C 池正上方的虛線子標頭', async () => {
  await mountAgy()
  const row = await openAgyPop()
  const head = row.querySelector('.quota-pop-head')!
  assert.equal(head.classList.contains('two-switch'), false)
  assert.equal(head.querySelector('.quota-head-break'), null)
  assert.equal(head.querySelectorAll('.quota-disable').length, 1)
  const subhead = row.querySelector('.quota-pool-subhead')!
  assert.ok(subhead, 'AGY 有 C 池虛線子標頭')
  assert.match(subhead.textContent ?? '', /C · Claude \/ GPT 池/)
  assert.equal(subhead.querySelectorAll('.quota-disable').length, 1)
  assert.ok(subhead.nextElementSibling?.classList.contains('quota-pool-group'), '子標頭緊鄰 C 池明細')
})

it('popover 單顆開關的列：head 不換行', async () => {
  await mountAgy()
  await until(() => document.querySelector('.quota-hp.claude') !== null, 'claude 格')
  await click(document.querySelector('.quota-hp.claude .quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const row = [...document.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.claude'))!
  const head = row.querySelector('.quota-pop-head')!
  assert.equal(head.classList.contains('two-switch'), false)
  assert.equal(head.querySelector('.quota-head-break'), null)
})

it('popover：被點名撞限的窗顯示 0%、沒有第二行用完也沒有撞限明細行，CLI 原文進列上的重置 tooltip', async () => {
  await mountAgy()
  await act(async () => {
    useStore.setState((s) => ({
      quota: {
        ...s.quota,
        agy: {
          ...(s.quota.agy as object),
          five_hour: { used_pct: 88, resets_at: new Date(Date.now() + 4 * 3_600_000).toISOString(), low: true, critical: false, observed_at: null },
          limit_hit: { message: 'Gemini quota reached', until: new Date(Date.now() + 7_200_000).toISOString(), at: new Date().toISOString(), bucket: 'gemini' },
        },
      },
    }) as never)
  })
  const row = await openAgyPop()
  const rows = [...row.querySelector<HTMLElement>('.quota-pool-group')!.querySelectorAll<HTMLElement>('.quota-pool-win')]
  assert.equal(rows.length, 2, 'G 拆兩列')
  assert.equal(rows[0].querySelector('.quota-bar-pct')?.textContent, '0')
  assert.equal(rows[0].querySelectorAll('.quota-blocked-note').length, 0)
  assert.equal(rows[0].querySelector('.quota-limit-mark'), null, '條列不再標「限」')
  assert.equal(rows[1].querySelector('.quota-limit-mark'), null)
  assert.equal(row.querySelectorAll('.quota-pop-line.limit-hit').length, 0, '被點名窗已有列，撞限明細行不再重複時間')
  assert.match(rows[0].querySelector('.quota-reset')?.getAttribute('title') ?? '', /Gemini quota reached/, 'CLI 原文併進該列 ↻ 的重置時刻 tooltip')
})
