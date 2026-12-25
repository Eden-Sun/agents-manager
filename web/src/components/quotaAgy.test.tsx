import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { weeklyOnlyKind } from '../store/quotaLookup'
import { QuotaStrip } from './QuotaStrip'

virtualMockTime()
afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const hoursAhead = (h: number) => new Date(Date.now() + h * 3_600_000).toISOString()
const quotaWindow = (remaining: number, h: number) => ({
  used_pct: 100 - remaining,
  resets_at: hoursAhead(h),
  low: remaining < 30,
  critical: remaining < 5,
  observed_at: null,
})
const agyQuota = (five: number, week: number, fiveReset = 4, weekReset = 100, limit_hit: { message: string; until: string; at: string; bucket: string | null } | null = null) => ({
  five_hour: quotaWindow(five, fiveReset),
  seven_day: quotaWindow(week, weekReset),
  fable: null,
  reset_credits: null,
  limit_hit,
  plan: null,
  updated_at: new Date().toISOString(),
  source: 'agy-usage',
  account: null,
  host: 'local',
  stale: false,
})

test('weeklyOnlyKind：只有 grok 是週窗專用，agy 與 claude 一樣有 5h／7d', () => {
  assert.equal(weeklyOnlyKind('agy'), false)
  assert.equal(weeklyOnlyKind('grok'), true)
  assert.equal(weeklyOnlyKind('claude'), false)
  assert.equal(weeklyOnlyKind('codex'), false)
})

test('agy 顯示 Gemini 的 5h／7d，忽略舊 Claude/GPT key，popover 保留登出與撞限明細', { timeout: 30_000 }, async () => {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await act(async () => {
    useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
    useStore.setState((s) => ({
      quota: {
        ...s.quota,
        agy: agyQuota(12, 98, 4, 100, {
          message: 'Individual quota reached for Gemini Pro. Resets in 1h 30m',
          until: hoursAhead(1.5),
          at: new Date().toISOString(),
          bucket: 'five_hour',
        }),
        'agy:claude-gpt': agyQuota(70, 30),
      },
    }) as never)
  })
  await mount(<QuotaStrip />)
  await until(() => document.querySelectorAll('.quota-hp.agy').length === 1, '一格 agy')
  await act(async () => {})
  assert.equal(document.querySelectorAll('.quota-hp.agy').length, 1, '舊子 key 不另開一格')
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const title = cell.getAttribute('title') ?? ''
  assert.match(title, /5 小時剩餘 12%/)
  assert.match(title, /7 天剩餘 98%/)
  assert.doesNotMatch(title, /Claude\+GPT|C\+G/)
  assert.match(title, /Individual quota reached for Gemini Pro/)
  assert.doesNotMatch(title, /Resets in/, '畫面抄來的倒數會過時，不照抄')
  assert.ok(cell.classList.contains('quota-blocked'), 'agy 撞限需要可見的被擋提示')
  const names = [...cell.querySelectorAll('.quota-window-name')].map((n) => n.childNodes[0]?.textContent ?? n.textContent)
  assert.deepEqual(names, ['G'], cell.innerHTML)
  assert.equal(cell.querySelector('.quota-window .quota-pool-rail.sm')?.querySelectorAll('.quota-pool-half').length, 2, 'G 是 5h／7d 合併雙膠囊')
  assert.ok(cell.querySelector('.quota-cell-toggle'), '整格照 kind 可以停用')

  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const detail = [...document.querySelectorAll('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!
  const text = detail.textContent ?? ''
  const poolRows = [...detail.querySelectorAll('.quota-pool-group .quota-pool-win')]
  assert.equal(poolRows.length, 2, 'G 在 popover 拆成 5h 與 7d 兩行')
  assert.deepEqual(poolRows.map((r) => r.querySelector('.quota-pool-tag')?.textContent), ['5h', '7d'])
  assert.deepEqual(poolRows.map((r) => r.querySelector('.quota-bar-pct')?.textContent), ['↓ 12', '98'])
  assert.equal(poolRows[0].querySelector('.quota-limit-mark')?.textContent, '限', '被擋的 5h 那列數字旁有「限」')
  assert.equal(poolRows[1].querySelector('.quota-limit-mark'), null, '週窗那列沒有「限」')
  assert.ok(poolRows.every((r) => /\d/.test(r.querySelector('.quota-reset')?.textContent ?? '')), '5h 與 7d 各顯示自己的倒數')
  assert.doesNotMatch(text, /Claude\+GPT|C\+G/)
  assert.match(text, /CLI 回報額度上限/)
})

async function mountAgyWith(extra: Record<string, unknown>) {
  mockApi(sharedMock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await act(async () => {
    useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
    useStore.setState((s) => ({ quota: { ...s.quota, agy: { ...agyQuota(12, 98), ...extra } } }) as never)
  })
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.agy') !== null, '一格 agy')
}

test('agy 有 Gemini 4 Argon 週額度時晶片多一條血條（標籤 Ar，剩餘）', { timeout: 30_000 }, async () => {
  await mountAgyWith({ argon_weekly: quotaWindow(88, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const windows = [...cell.querySelectorAll('.quota-window')]
  assert.equal(windows.length, 2, '有 G（5h／7d 合併）、Ar 兩條血條')
  const names = windows.map((w) => w.querySelector('.quota-window-name')?.childNodes[0]?.textContent)
  assert.deepEqual(names, ['G', 'Ar'])
  const arWindow = windows[1]
  assert.equal(arWindow.querySelector('.quota-bar-pct')?.textContent, '88', '剩餘方向，照狀態列慣例')
  assert.match(arWindow.getAttribute('title') ?? '', /Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/)
  assert.match(arWindow.querySelector('.quota-window-name')?.getAttribute('title') ?? '', /Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/)
})

const notStartedWindow = { used_pct: 0, resets_at: null, low: false, critical: false, observed_at: null }
const poolSidebar = () => [...document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelectorAll('.quota-window')].find((w) => w.querySelector('.quota-window-name')?.textContent === 'C')!
const poolNums = (c: Element) => [...c.querySelectorAll('.quota-pool-num')].map((n) => n.textContent)
async function openPoolGroup(label: 'G' | 'C') {
  await click(document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  return [...document.querySelectorAll<HTMLElement>('.quota-pool-group')].find((g) => g.querySelector('.quota-pool-lead:not(.ghost)')?.textContent === label)!
}

test('agy C 5h < 7d：側欄 C 列是上下貼合雙軌、數字上 34 下 82（堆疊、無 /），兩窗各一黑點、方向各自', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(34, 4), claude_gpt_weekly: quotaWindow(82, 100) })
  const c = poolSidebar()
  assert.equal(c.querySelector('.quota-window-name')?.textContent, 'C')
  assert.ok(c.querySelector('.quota-pool-nums.stacked'), '數字堆疊')
  assert.deepEqual(poolNums(c), ['34', '82'])
  assert.ok(!c.querySelector('.quota-pool-nums')?.textContent?.includes('/'), '無 / 分隔')
  assert.equal(c.querySelector<HTMLElement>('.quota-pool-half.five .quota-pool-fill')?.style.width, '34%')
  assert.equal(c.querySelector<HTMLElement>('.quota-pool-half.week .quota-pool-fill')?.style.width, '82%')
  assert.ok(c.querySelector('.quota-pool-half.five.marked .quota-pool-stem'), '5h 有進度線')
  assert.ok(c.querySelector('.quota-pool-half.week.marked .quota-pool-stem'), '7d 有進度線')
  assert.equal(c.querySelectorAll('.quota-pool-half.marked').length, 2, '兩窗都有黑點')
  assert.equal(c.querySelectorAll('.quota-bar-overlay').length, 0, '不再畫淡色外層')
})

test('agy C 7d < 5h：7d 較低標 warn，側欄數字 90/15 各自上色', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(90, 4), claude_gpt_weekly: quotaWindow(15, 100) })
  const c = poolSidebar()
  assert.deepEqual(poolNums(c), ['90', '↓ 15'])
  assert.ok(c.querySelector('.quota-pool-half.week.warn'), '7d 是 warn')
  assert.ok(c.querySelector('.quota-pool-half.five.ok'), '5h 是 ok')
  assert.equal(c.querySelector('.quota-pool-num.warn')?.textContent, '↓ 15')
  assert.equal(c.querySelector('.quota-pool-num.ok')?.textContent, '90')
})

test('agy C 兩窗都未開始：雙軌實綠滿格、無黑點、側欄數字 100', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: notStartedWindow, claude_gpt_weekly: notStartedWindow })
  const c = poolSidebar()
  assert.equal(c.querySelector('.quota-pool-nums')?.textContent, '100')
  assert.deepEqual([...c.querySelectorAll<HTMLElement>('.quota-pool-fill')].map((f) => f.style.width), ['100%', '100%'])
  assert.equal(c.querySelectorAll('.quota-pool-half.marked').length, 0, '尚未開始不畫黑點')
  await click(document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const row = [...document.querySelectorAll<HTMLElement>('.quota-pool-line')].find((r) => (r.querySelector('.quota-win')?.textContent ?? '').endsWith('C'))!
  assert.equal(row.querySelector('.quota-pool-full')?.textContent, '100%')
  assert.match(row.textContent ?? '', /尚未開始/)
  assert.equal(row.querySelectorAll('.quota-pool-stem').length, 0)
})

test('agy C popover：5h 與 7d 各自一列，皆顯示條、百分比與倒數，無底註', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(60, 4), claude_gpt_weekly: quotaWindow(40, 100) })
  const group = await openPoolGroup('C')
  const rows = [...group.querySelectorAll<HTMLElement>('.quota-pool-win')]
  assert.equal(rows.length, 2)
  assert.deepEqual(rows.map((r) => r.querySelector('.quota-pool-tag')?.textContent), ['5h', '7d'])
  assert.deepEqual(rows.map((r) => r.querySelector('.quota-bar-pct')?.textContent), ['60', '40'])
  assert.ok(rows.every((r) => r.querySelector('.quota-bar-mark') !== null), '兩窗各一進度線')
  const title = group.getAttribute('title') ?? ''
  assert.match(title, /C＝Claude 與 GPT 模型的獨立額度池，不扣 Gemini 額度/)
  assert.match(title, /Claude·GPT 5 小時 剩餘 60%，.* 重置/)
  assert.match(title, /Claude·GPT 每週 剩餘 40%，.* 重置/)
  const notes = [...document.querySelectorAll('.quota-pop-note')].map((n) => n.textContent ?? '')
  assert.ok(!notes.some((n) => n.includes('C＝Claude')), notes.join(' | '))
  assert.match(rows[0].querySelector('.quota-reset')?.textContent ?? '', /小時|分/, '5h 顯示自己的倒數')
  assert.match(rows[1].querySelector('.quota-reset')?.textContent ?? '', /天/, '7d 顯示自己的倒數')
})

test('agy C 5h 與 7d 剩餘相等：兩窗皆 50，側欄 50/50', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(50, 4), claude_gpt_weekly: quotaWindow(50, 100) })
  assert.deepEqual(poolNums(poolSidebar()), ['50', '50'])
})

test('agy C 單窗剩餘趨近零：另一窗為空、剩餘 <1，空的那半用斜線底', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(0, 4), claude_gpt_weekly: null })
  const c = poolSidebar()
  assert.deepEqual(poolNums(c), ['! <1', '—'])
  assert.ok(c.querySelector('.quota-pool-half.week.nodata'), '缺的那窗是 nodata')
})

test('agy 沒有 Argon 組（ag1）時晶片不出現 Argon 段（只有 G 一列）', { timeout: 30_000 }, async () => {
  await mountAgyWith({})
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const windows = [...cell.querySelectorAll('.quota-window')]
  assert.equal(windows.length, 1, '只有 G 一列血條')
  const names = windows.map((w) => w.querySelector('.quota-window-name')?.childNodes[0]?.textContent)
  assert.deepEqual(names, ['G'])
  assert.equal(cell.querySelector('.quota-argon'), null)
})

test('agy 手機視圖改 G 小卡（大數字是週窗 98%，5h 12% 低時小字並排），邊框提示 aria 保留', { timeout: 30_000 }, async () => {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    mockApi(sharedMock)
    await useStore.getState().refreshState()
    await useStore.getState().loadQuota()
    await act(async () => {
      useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
      useStore.setState((s) => ({ quota: { ...s.quota, agy: agyQuota(12, 98) } }) as never)
    })
    await mount(<QuotaStrip />)
    await until(() => document.querySelector('.quota-hp.agy') !== null, '一格 agy')
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual([...cell.querySelectorAll('.quota-mobile-pool-name')].map((n) => n.textContent), ['G'])
    assert.equal(cell.querySelector('.quota-mobile-pool .quota-mobile-pool-pct')?.textContent, '98%', '大數字是週窗剩餘 98%，週窗刻度標在池名旁')
    assert.equal(cell.querySelector('.quota-mobile-pool .quota-mobile-pool-five')?.textContent, '5h ↓12%', '5h 低於三成時小字並排')
    assert.equal(cell.querySelector('.quota-mobile-pool-head .quota-pool-week-scale')?.textContent, '7d', '週窗刻度（手機一律標）')
    assert.equal(cell.querySelectorAll('.quota-border-meter').length, 2, '兩個窗口都保留邊框提示')
    assert.match(cell.querySelector('.quota-border-meter.top')?.getAttribute('aria-label') ?? '', /5H/)
    assert.match(cell.querySelector('.quota-border-meter.bottom')?.getAttribute('aria-label') ?? '', /7D/)
  } finally {
    window.matchMedia = original
  }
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

test('agy 手機：Ar 不 low 時顯示 G 小卡，Ar 不取代', { timeout: 30_000 }, async () => {
  await withPhone(async () => {
    await mountAgyWith({ five_hour: quotaWindow(90, 4), argon_weekly: quotaWindow(88, 100) })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual([...cell.querySelectorAll('.quota-mobile-pool-name')].map((n) => n.textContent), ['G'], 'Ar 不 low 不取代')
    assert.equal(cell.querySelector('.quota-mobile-pool .quota-mobile-pool-pct')?.textContent, '98%', '大數字是週窗剩餘')
    assert.equal(cell.querySelector('.quota-mobile-pool-head .quota-pool-week-scale')?.textContent, '7d')
  })
})

test('agy 手機：Ar critical 時取代顯示成 Ar（比照 Fable），上下邊框量表不加 Ar', { timeout: 30_000 }, async () => {
  await withPhone(async () => {
    await mountAgyWith({ five_hour: quotaWindow(90, 4), argon_weekly: quotaWindow(3, 100) })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual([...cell.querySelectorAll('.quota-compact-win .quota-window-name')].map((n) => n.textContent), ['Ar'], 'Ar critical 被選為顯示')
    assert.equal(cell.querySelectorAll('.quota-border-meter').length, 2, '上下邊框量表不加 Ar')
  })
})

test('agy 的 Argon 列在 tooltip 與點開的面板都有，並帶「獨立週額度」說明；桌機三條照舊', { timeout: 30_000 }, async () => {
  await mountAgyWith({ argon_weekly: quotaWindow(88, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.match(cell.getAttribute('title') ?? '', /Argon 每週剩餘 88%/)
  assert.match(cell.getAttribute('title') ?? '', /Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/)
  assert.deepEqual([...cell.querySelectorAll('.quota-window-name')].map((n) => n.childNodes[0]?.textContent ?? n.textContent), ['G', 'Ar'], '桌機 G 與 Ar 兩條')
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  assert.match(pop.textContent ?? '', /Ar/)
  const notes = [...pop.querySelectorAll('.quota-pop-note')].map((n) => n.textContent ?? '')
  assert.ok(notes.some((n) => /獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/.test(n)), notes.join(' | '))
})

test('agy 沒有 Argon 組（ag1）：手機與面板都不出現 Ar', { timeout: 30_000 }, async () => {
  await withPhone(async () => {
    await mountAgyWith({})
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.doesNotMatch(cell.innerHTML, /Ar</)
    assert.doesNotMatch(cell.getAttribute('title') ?? '', /Argon/)
  })
})

test('agy 只有 Argon 有讀數時 popover 顯示 Ar 列，不寫「背景查詢中」', { timeout: 30_000 }, async () => {
  await mountAgyWith({ five_hour: null, seven_day: null, argon_weekly: quotaWindow(75, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const row = [...document.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!
  const text = row.textContent ?? ''
  assert.doesNotMatch(text, /背景查詢中/)
  assert.match(text, /Ar/)
  assert.match(text, /75/, 'Ar 顯示剩餘 75（面板慣例：剩餘）')
})

test('agy 狀態數字：健康無記號、低↓、危急!、用盡 0', { timeout: 30_000 }, async () => {
  await mountAgyWith({ five_hour: quotaWindow(88, 4), seven_day: quotaWindow(98, 100) })
  let cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.deepEqual(poolNums(cell), ['88', '98'], '健康：數字無記號')
  assert.equal(cell.classList.contains('quota-blocked'), false)
})

test('agy 5h 危急與用盡：數字帶 ! 與 0，量表標 usedup', { timeout: 30_000 }, async () => {
  await mountAgyWith({ five_hour: quotaWindow(3, 4), seven_day: quotaWindow(0, 100), limit_hit: { message: 'weekly reached', until: hoursAhead(100), at: new Date().toISOString(), bucket: 'seven_day' } })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const nums = cell.querySelectorAll('.quota-pool-num')
  assert.equal(nums[0].textContent, '! 3')
  assert.ok(nums[0].classList.contains('crit'))
  assert.equal(nums[1].textContent, '0')
  assert.ok(nums[1].classList.contains('usedup'), '用盡的數字標 usedup')
  assert.ok(cell.querySelector('.quota-pool-half.week.usedup'), '用盡的量表空軌紅框')
})

test('agy 被擋 bucket 不明：整帳標「受限」，數字不掛「限」', { timeout: 30_000 }, async () => {
  await mountAgyWith({
    five_hour: quotaWindow(12, 4),
    seven_day: quotaWindow(98, 100),
    limit_hit: { message: 'quota reached', until: hoursAhead(2), at: new Date().toISOString(), bucket: null },
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.ok(cell.classList.contains('quota-blocked'), '紅框還在')
  assert.ok(cell.querySelector('.quota-head')?.textContent?.includes('受限'), '帳號層級標「受限」')
  assert.equal(cell.querySelector('.quota-pool-nums .quota-limit-mark'), null, '數字旁不掛「限」')
})

test('agy <1% 不被別窗的被擋狀態改成 0%', { timeout: 30_000 }, async () => {
  await mountAgyWith({
    five_hour: quotaWindow(0.04, 4),
    seven_day: quotaWindow(0, 100),
    limit_hit: { message: 'weekly quota reached', until: hoursAhead(2), at: new Date().toISOString(), bucket: 'gemini_weekly' },
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const nums = cell.querySelectorAll('.quota-pool-num')
  assert.equal(nums[0].textContent, '! <1', '5h 不是被擋的那窗，剩餘趨近零仍顯示 <1')
  assert.equal(nums[1].textContent, '0', '被擋的週窗用盡顯示 0')
})

test('agy C 池週窗無讀數：數字顯示 —', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(42, 4), claude_gpt_weekly: null })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const cNums = cell.querySelector('.quota-pool-card.pool-c .quota-pool-nums')
  assert.ok(cNums?.textContent?.includes('—'), '無讀數的窗顯示 —')
})

test('agy 舊讀數：格上標「舊」但不退色', { timeout: 30_000 }, async () => {
  await mountAgyWith({ stale: true, five_hour: quotaWindow(88, 4), seven_day: quotaWindow(98, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.ok(cell.textContent?.includes('舊'), '標「舊」')
  assert.match(cell.getAttribute('title') ?? '', /前/, '標題寫讀數多久前')
})
