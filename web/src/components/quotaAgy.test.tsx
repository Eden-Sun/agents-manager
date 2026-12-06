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
  assert.ok(cell.classList.contains('quota-blocked'), 'agy 撞限需要可見的被擋提示')
  const collapsed = document.querySelector('.quota-open')?.classList.contains('collapsed')
  const names = [...cell.querySelectorAll('.quota-window-name')].map((n) => n.textContent)
  assert.deepEqual(names, collapsed ? ['5h'] : ['5h', '7d'], cell.innerHTML)
  assert.ok(cell.querySelector('.quota-cell-toggle'), '整格照 kind 可以停用')

  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const detail = [...document.querySelectorAll('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!
  const text = detail.textContent ?? ''
  assert.deepEqual([...detail.querySelectorAll('.quota-pop-line:not(.limit-hit) > .quota-win')].map((n) => n.textContent?.replace(/[⏱📅]/gu, '').trim()), ['5h', '7d'])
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

test('agy 有 Gemini 4 Argon 週額度時晶片出現第三條血條（標籤 Ar，剩餘）', { timeout: 30_000 }, async () => {
  await mountAgyWith({ argon_weekly: quotaWindow(88, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const windows = [...cell.querySelectorAll('.quota-window')]
  assert.equal(windows.length, 3, '有 5h、7d、Ar 三條血條')
  const names = windows.map((w) => w.querySelector('.quota-window-name')?.textContent)
  assert.deepEqual(names, ['5h', '7d', 'Ar'])
  const arWindow = windows[2]
  assert.equal(arWindow.querySelector('.quota-bar-pct')?.textContent, '88', '剩餘方向，照狀態列慣例')
  assert.match(arWindow.getAttribute('title') ?? '', /Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/)
  assert.match(arWindow.querySelector('.quota-window-name')?.getAttribute('title') ?? '', /Gemini 4 Argon 獨立週額度，不扣 Gemini 額度，沒有 5 小時限制/)
})

const notStartedWindow = { used_pct: 0, resets_at: null, low: false, critical: false, observed_at: null }

test('agy 有 Claude·GPT 池時晶片合併成單列 C（瓶頸 5h，7d 較高時畫外層）', { timeout: 30_000 }, async () => {
  await mountAgyWith({
    claude_gpt_five_hour: quotaWindow(60, 4),
    claude_gpt_weekly: quotaWindow(100, 100),
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const windows = [...cell.querySelectorAll('.quota-window')]
  const names = windows.map((w) => w.querySelector('.quota-window-name')?.textContent)
  assert.deepEqual(names, ['5h', '7d', 'C'])
  assert.equal(windows[2].querySelector('.quota-bar-pct')?.textContent, '60', '瓶頸剩餘')
  assert.equal(windows[2].querySelector<HTMLElement>('.quota-bar-overlay')?.style.width, '100%', '7d 較高畫外層')
})

test('agy C 兩窗都未開始：實色滿格、無外層、不標瓶頸', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: notStartedWindow, claude_gpt_weekly: notStartedWindow })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const c = [...cell.querySelectorAll('.quota-window')][2]
  assert.equal(c.querySelector('.quota-window-name')?.textContent, 'C')
  assert.equal(c.querySelector('.quota-bar-pct')?.textContent, '100')
  assert.equal(c.querySelector('.quota-bar-overlay'), null, '不畫淡層')
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const row = document.querySelector<HTMLElement>('.quota-pool-line')!
  assert.match(row.textContent ?? '', /尚未開始/)
  assert.equal(row.querySelector('.quota-pool-tag'), null, '尚未開始不標 5h／7d')
})

test('agy C 瓶頸為 5h（5h 較低）：標 5h，7d 較高畫外層', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(20, 4), claude_gpt_weekly: quotaWindow(70, 100) })
  const c = [...document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelectorAll('.quota-window')][2]
  assert.equal(c.querySelector('.quota-bar-pct')?.textContent, '20')
  assert.equal(c.querySelector<HTMLElement>('.quota-bar-overlay')?.style.width, '70%')
})

test('agy C 瓶頸為 7d（7d 較低）：標 7d，5h 較高畫外層並帶 crit 色', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(90, 4), claude_gpt_weekly: quotaWindow(15, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const c = [...cell.querySelectorAll('.quota-window')][2]
  assert.equal(c.querySelector('.quota-bar-pct')?.textContent, '15')
  assert.equal(c.querySelector<HTMLElement>('.quota-bar-overlay')?.style.width, '90%')
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  assert.equal(document.querySelector('.quota-pool-line .quota-pool-tag')?.textContent, '7d')
})

test('agy C 5h 與 7d 剩餘相等：瓶頸選 5h，不畫外層', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(50, 4), claude_gpt_weekly: quotaWindow(50, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const c = [...cell.querySelectorAll('.quota-window')][2]
  assert.equal(c.querySelector('.quota-bar-overlay'), null)
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  assert.equal(document.querySelector('.quota-pool-line .quota-pool-tag')?.textContent, '5h')
})

test('agy C 單窗撞限 0%：只有那窗、剩餘 0、無外層', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(0, 4), claude_gpt_weekly: null })
  const c = [...document.querySelector<HTMLElement>('.quota-hp.agy')!.querySelectorAll('.quota-window')][2]
  assert.equal(c.querySelector('.quota-window-name')?.textContent, 'C')
  assert.equal(c.querySelector('.quota-bar-pct')?.textContent, '<1', '0% 顯示 <1')
  assert.equal(c.querySelector('.quota-bar-overlay'), null)
})

test('agy C popover 列的 title 含池說明與兩窗各自剩餘與重置，底註不再渲染', { timeout: 30_000 }, async () => {
  await mountAgyWith({ claude_gpt_five_hour: quotaWindow(60, 4), claude_gpt_weekly: quotaWindow(40, 100) })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開啟')
  const row = document.querySelector<HTMLElement>('.quota-pool-line')!
  const title = row.getAttribute('title') ?? ''
  assert.match(title, /C＝Claude 與 GPT 模型的獨立額度池，不扣 Gemini 額度/)
  assert.match(title, /Claude·GPT 5 小時 剩餘 60%，.* 重置/)
  assert.match(title, /Claude·GPT 每週 剩餘 40%，.* 重置/)
  const notes = [...document.querySelectorAll('.quota-pop-note')].map((n) => n.textContent ?? '')
  assert.ok(!notes.some((n) => n.includes('C＝Claude')), notes.join(' | '))
})

test('agy 沒有 Argon 組（ag1）時晶片不出現 Argon 段（只有 5h／7d 兩列）', { timeout: 30_000 }, async () => {
  await mountAgyWith({})
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  const windows = [...cell.querySelectorAll('.quota-window')]
  assert.equal(windows.length, 2, '只有兩列血條')
  const names = windows.map((w) => w.querySelector('.quota-window-name')?.textContent)
  assert.deepEqual(names, ['5h', '7d'])
  assert.equal(cell.querySelector('.quota-argon'), null)
})

test('agy 手機視圖沿用 claude 的緊縮規則並保留 5h／7d 邊框提示', { timeout: 30_000 }, async () => {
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
    assert.deepEqual([...cell.querySelectorAll('.quota-compact-win .quota-window-name')].map((n) => n.textContent), ['5h'])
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

test('agy 手機：Ar 不 low 時照舊只顯示 7d', { timeout: 30_000 }, async () => {
  await withPhone(async () => {
    await mountAgyWith({ five_hour: quotaWindow(90, 4), argon_weekly: quotaWindow(88, 100) })
    const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual([...cell.querySelectorAll('.quota-compact-win .quota-window-name')].map((n) => n.textContent), ['7d'], 'Ar 不 low 不取代')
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
  assert.deepEqual([...cell.querySelectorAll('.quota-window-name')].map((n) => n.textContent), ['5h', '7d', 'Ar'], '桌機三條')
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
