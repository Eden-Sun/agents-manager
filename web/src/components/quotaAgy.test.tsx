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
  assert.match(title, /5 小時剩餘 0%/)
  assert.match(title, /7 天剩餘 98%/)
  assert.doesNotMatch(title, /Claude\+GPT|C\+G/)
  assert.match(title, /Individual quota reached for Gemini Pro/)
  assert.doesNotMatch(title, /Resets in/, '畫面抄來的倒數會過時，不照抄')
  assert.equal(cell.classList.contains('quota-blocked'), false, '方案 A 不畫紅框')
  assert.match(cell.querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/, '被擋的 5h 列改寫 0% ↻')
  const names = [...cell.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent)
  assert.deepEqual(names, ['5h', '7d'], cell.innerHTML)
  assert.equal(cell.querySelectorAll('.q-row').length, 2, 'G 是 5h／7d 兩列（5h 被擋改寫「用完」不畫條）')
  assert.equal(cell.querySelector('input'), null, '方案 A：額度列不放任何勾選框，標記已用盡在點開的面板裡')

  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const detail = [...document.querySelectorAll('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!
  const text = detail.textContent ?? ''
  const poolRows = [...detail.querySelectorAll('.quota-pool-group .quota-pool-win')]
  assert.equal(poolRows.length, 2, 'G 在 popover 拆成 5h 與 7d 兩行')
  assert.deepEqual(poolRows.map((r) => r.querySelector('.quota-pool-tag')?.textContent), ['5h', '7d'])
  assert.deepEqual(poolRows.map((r) => r.querySelector('.quota-bar-pct')?.textContent), ['0', '98'])
  assert.equal(poolRows[0].querySelector('.quota-limit-mark'), null, '條列不再標「限」')
  assert.equal(poolRows[1].querySelector('.quota-limit-mark'), null, '週窗那列沒有「限」')
  assert.ok(poolRows.every((r) => /\d/.test(r.querySelector('.quota-reset')?.textContent ?? '')), '5h 與 7d 各顯示自己的倒數')
  assert.doesNotMatch(text, /Claude\+GPT|C\+G/)
  assert.doesNotMatch(text, /CLI 回報額度上限/, '被點名窗已在列上顯示 0%，撞限明細行不再畫')
  assert.equal(detail.querySelectorAll('.quota-pop-line.limit-hit').length, 0)
  assert.match(poolRows[0].querySelector('.quota-reset')?.getAttribute('title') ?? '', /Individual quota reached for Gemini Pro/, 'CLI 原文併進該列 ↻ 的重置時刻 tooltip')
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
  const rows = [...cell.querySelectorAll<HTMLElement>('.q-row')]
  assert.equal(rows.length, 3, '有 5h、7d、Ar 三列')
  assert.deepEqual(rows.map((w) => w.querySelector('.q-win')?.childNodes[0]?.textContent), ['5h', '7d', 'Ar'])
  const arWindow = rows[2]
  assert.equal(arWindow.querySelector('.q-num')?.textContent, '88%', '剩餘方向，照狀態列慣例')
  assert.match(arWindow.getAttribute('title') ?? '', /Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/)
})

const notStartedWindow = { used_pct: 0, resets_at: null, low: false, critical: false, observed_at: null }
const poolSidebar = () => document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelector<HTMLElement>('.q-claude, .q-claude-out')!
const poolNums = (c: Element) => [...c.querySelectorAll('.q-num')].map((n) => n.textContent)
async function openPoolGroup(label: 'G' | 'C') {
  await click(document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  return [...document.querySelectorAll<HTMLElement>('.quota-pool-group')].find((g) => g.querySelector('.quota-pool-lead:not(.ghost)')?.textContent === label)!
}

test('agy C 5h < 7d：Claude 區塊寫「Claude」加自己兩列，填色同數字', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(34, 4), claude_gpt_weekly: quotaWindow(82, 100) })
  const c = poolSidebar()
  assert.equal(c.querySelector('.q-subhead .quota-identity')?.textContent, 'Claude', 'Claude 區塊上方標「Claude」')
  assert.equal(c.querySelector('.q-subhead .quota-kind-icon'), null, 'Claude 區塊不帶 logo')
  assert.deepEqual(poolNums(c), ['34%', '82%'])
  assert.deepEqual([...c.querySelectorAll<HTMLElement>('.q-track em')].map((f) => f.style.width), ['34%', '82%'])
  assert.equal(c.querySelector('.quota-pool-stem'), null)
})

test('agy C 7d < 5h：7d 15% 是 low（琥珀）、5h 90% 照常', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(90, 4), claude_gpt_weekly: quotaWindow(15, 100) })
  const c = poolSidebar()
  assert.deepEqual(poolNums(c), ['90%', '15%'])
  const rows = c.querySelectorAll('.q-row')
  assert.ok(rows[1].classList.contains('low'), '7d 是 low')
  assert.ok(rows[0].classList.contains('ok'), '5h 是 ok')
})

test('agy C 兩窗都未開始：兩列皆 100% 滿格，popover 顯示還沒開始', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: notStartedWindow, claude_gpt_weekly: notStartedWindow })
  const c = poolSidebar()
  assert.deepEqual(poolNums(c), ['100%', '100%'])
  assert.deepEqual([...c.querySelectorAll<HTMLElement>('.q-track em')].map((f) => f.style.width), ['100%', '100%'])
  await click(document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const row = [...document.querySelectorAll<HTMLElement>('.quota-pool-line')].find((r) => (r.querySelector('.quota-win')?.textContent ?? '').endsWith('C'))!
  assert.equal(row.querySelector('.quota-bar-pct')?.textContent, '100')
  assert.match(row.textContent ?? '', /尚未開始/)
  assert.equal(row.querySelectorAll('.quota-bar-mark').length, 0, '未開始的窗沒有時間標記')
})

test('agy C popover：5h 與 7d 各自一列，皆顯示條、百分比與倒數，無底註', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(60, 4), claude_gpt_weekly: quotaWindow(40, 100) })
  const group = await openPoolGroup('C')
  const rows = [...group.querySelectorAll<HTMLElement>('.quota-pool-win')]
  assert.equal(rows.length, 2)
  assert.deepEqual(rows.map((r) => r.querySelector('.quota-pool-tag')?.textContent), ['5h', '7d'])
  assert.deepEqual(rows.map((r) => r.querySelector('.quota-bar-pct')?.textContent), ['60', '40'])
  assert.ok(rows.every((r) => r.querySelector('.quota-bar-mark') !== null), '每列一根時間標記')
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
  assert.deepEqual(poolNums(poolSidebar()), ['50%', '50%'])
})

test('agy C 只有一窗且剩 0：Claude 區塊改寫兩行淡字「用完」', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(0, 4), claude_gpt_weekly: null })
  const c = poolSidebar()
  assert.match(c.textContent ?? '', /Claude/)
  assert.match(c.querySelector('.q-claude-out')?.textContent ?? c.textContent ?? '', /0%/)
  assert.equal(c.querySelector('.q-num'), null, '不寫數字')
})

test('agy 沒有 Argon 組（ag1）時不出現 Ar 列（只有 Gemini 5h／7d）', { timeout: 30_000 }, async () => {
  await mountAgyWith({})
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const labels = [...cell.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent)
  assert.deepEqual(labels, ['5h', '7d'])
  assert.equal(cell.querySelector('.quota-argon'), null)
})

test('agy 手機視圖與桌機同格：5h／7d 兩列照常畫，aria 保留', { timeout: 30_000 }, async () => {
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
    assert.deepEqual([...cell.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent), ['5h', '7d'])
    assert.deepEqual([...cell.querySelectorAll('.q-num')].map((n) => n.textContent), ['12%', '98%'], '手機與桌機同格：兩列數字')
    assert.equal(cell.querySelector('.quota-border-meter'), null, '邊框量表已移除')
    assert.match(cell.querySelector('.quota-bars-open')?.getAttribute('aria-label') ?? '', /5 小時剩餘 12%/, '邊框提示改由按鈕 aria 保留')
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

test('agy 手機：Ar 排在 Gemini 兩列下方第三列，不取代', { timeout: 30_000 }, async () => {
  await withPhone(async () => {
    await mountAgyWith({ five_hour: quotaWindow(90, 4), argon_weekly: quotaWindow(88, 100) })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual([...cell.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent), ['5h', '7d', 'Ar'])
    assert.equal(cell.querySelectorAll('.q-rows').length, 1, 'Ar 在同一欄第三列')
  })
})

test('agy 手機：Ar 很低時同樣只是第三列（紅字），不取代 Gemini', { timeout: 30_000 }, async () => {
  await withPhone(async () => {
    await mountAgyWith({ five_hour: quotaWindow(90, 4), argon_weekly: quotaWindow(3, 100) })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual([...cell.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent), ['5h', '7d', 'Ar'])
    const arRow = [...cell.querySelectorAll('.q-row')].find((r) => r.querySelector('.q-win')?.childNodes[0]?.textContent === 'Ar')!
    assert.ok(arRow.classList.contains('bad'), '3% 是 bad')
    assert.equal(cell.querySelector('.quota-border-meter'), null, '邊框量表已移除')
  })
})

test('agy 的 Argon 列在 tooltip 與點開的面板都有，並帶「獨立週額度」說明；桌機三條照舊', { timeout: 30_000 }, async () => {
  await mountAgyWith({ argon_weekly: quotaWindow(88, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.match(cell.getAttribute('title') ?? '', /Argon 每週剩餘 88%/)
  assert.match(cell.getAttribute('title') ?? '', /Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/)
  assert.deepEqual([...cell.querySelectorAll('.q-win')].map((n) => n.childNodes[0]?.textContent), ['5h', '7d', 'Ar'], '桌機 Gemini 兩列加 Ar')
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

test('agy 狀態數字：健康照數字顯示，無記號', { timeout: 30_000 }, async () => {
  await mountAgyWith({ five_hour: quotaWindow(88, 4), seven_day: quotaWindow(98, 100) })
  let cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.deepEqual(poolNums(cell), ['88%', '98%'], '健康：數字無記號')
  assert.equal(cell.classList.contains('quota-blocked'), false)
})

test('agy 5h 很低顯示紅字 3%，7d 用盡改寫「用完」', { timeout: 30_000 }, async () => {
  await mountAgyWith({ five_hour: quotaWindow(3, 4), seven_day: quotaWindow(0, 100), limit_hit: { message: 'weekly reached', until: hoursAhead(100), at: new Date().toISOString(), bucket: 'seven_day' } })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const rows = cell.querySelectorAll('.q-row')
  assert.equal(rows[0].querySelector('.q-num')?.textContent, '3%')
  assert.ok(rows[0].classList.contains('bad'), '3% 是 bad')
  assert.match(rows[1].querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/, '用盡改寫 0% ↻')
  assert.equal(rows[1].querySelector('.q-num'), null, '不寫數字')
})

test('agy 被擋 bucket 不明：每窗改寫「用完」，不標受限、不寫數字', { timeout: 30_000 }, async () => {
  await mountAgyWith({
    five_hour: quotaWindow(12, 4),
    seven_day: quotaWindow(98, 100),
    limit_hit: { message: 'quota reached', until: hoursAhead(2), at: new Date().toISOString(), bucket: null },
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.equal(cell.classList.contains('quota-blocked'), false, '不再畫紅框')
  assert.equal(cell.querySelector('.quota-limit-mark'), null, '不再標「受限」或「限」')
  assert.ok((cell.querySelectorAll('.q-usedup').length ?? 0) >= 2, '每窗改寫「用完」')
  assert.equal(cell.querySelector('.q-num'), null, '不寫數字')
})

test('agy 剩 0（趨近零）與被擋的窗都改寫「用完」，不寫 0% 或 <1%', { timeout: 30_000 }, async () => {
  await mountAgyWith({
    five_hour: quotaWindow(0.04, 4),
    seven_day: quotaWindow(0, 100),
    limit_hit: { message: 'weekly quota reached', until: hoursAhead(2), at: new Date().toISOString(), bucket: 'gemini_weekly' },
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const rows = cell.querySelectorAll('.q-row')
  assert.match(rows[0].querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/, '5h 顯示為 0 時改寫 0% ↻')
  assert.match(rows[1].querySelector('.q-usedup')?.textContent ?? '', /^0% ↻/, '被擋的週窗改寫 0% ↻')
  assert.equal(cell.querySelector('.q-num'), null)
})

test('agy C 池週窗無讀數：Claude 區塊只畫有讀數的 5h 列', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(42, 4), claude_gpt_weekly: null })
  assert.deepEqual(poolNums(poolSidebar()), ['42%'])
})

test('agy 舊讀數：名字旁只有黃點，年齡只在 tooltip', { timeout: 30_000 }, async () => {
  await mountAgyWith({ stale: true, five_hour: quotaWindow(88, 4), seven_day: quotaWindow(98, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const dot = cell.querySelector('.quota-head .q-stale-dot')
  assert.ok(dot, '名字旁有黃點')
  assert.match(dot!.getAttribute('title') ?? '', /前/, '點的 tooltip 寫讀數多久前')
  assert.equal(cell.querySelector('.quota-head .quota-window-stale'), null, '格頭不再放「舊」字')
  assert.equal(cell.querySelector('.quota-age-hint'), null, '格頭不再放 6h 之類的年齡字')
  assert.match(cell.getAttribute('title') ?? '', /前/, '標題寫讀數多久前')
})
