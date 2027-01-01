import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { useRef } from 'react'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { computeDailyMarks, formatDailySummary, type QuotaHistorySample } from '../lib/quotaDailyMarks'
import { parseQuotaHistoryResponse, resetQuotaHistoryCache } from '../api/quotaHistory'
import { QuotaDailyMarks } from './QuotaDailyMarks'
import { QuotaStrip } from './QuotaStrip'

afterEach(unmountAll)
before(setupDom)
after(teardownDom)

const HOUR = 3_600_000
const DAY = 24 * HOUR

function Host({
  samples,
  currentLeftPct,
  resetsAt,
  now,
  factor = 1,
  width = 160,
}: {
  samples: QuotaHistorySample[]
  currentLeftPct: number
  resetsAt: string
  now: number
  factor?: number
  width?: number
}) {
  const ref = useRef<HTMLSpanElement>(null)
  return (
    <span
      ref={(el) => {
        ref.current = el
        if (el) {
          el.getBoundingClientRect = () => ({ width, height: 6, top: 0, left: 0, right: width, bottom: 6, x: 0, y: 0, toJSON: () => ({}) })
        }
      }}
      className="quota-bar-wrap"
    >
      <QuotaDailyMarks wrapRef={ref} samples={samples} currentLeftPct={currentLeftPct} resetsAt={resetsAt} now={now} factor={factor} />
    </span>
  )
}

test('computeDailyMarks places ticks and gaps from fixed samples', () => {
  const now = Date.parse('2026-12-28T12:00:00Z')
  const resetsAt = new Date(now + (3 * DAY + 17 * HOUR)).toISOString()
  const samples: QuotaHistorySample[] = [
    { at: now - 72 * HOUR, leftPct: 95 },
    { at: now - 48 * HOUR, leftPct: 81 },
    { at: now - 24 * HOUR, leftPct: 68 },
    { at: now - HOUR, leftPct: 58 },
  ]
  const layout = computeDailyMarks({ samples, currentLeftPct: 57, resetsAt, now, barWidthPx: 220 })
  assert.deepEqual(
    layout.ticks.map((t) => [t.day, Math.round(t.posPct)]),
    [[1, 68], [2, 81], [3, 95]],
  )
  assert.deepEqual(
    layout.gaps.map((g) => [g.label, g.deltaText]),
    [['d0', '−11'], ['d1', '−13'], ['d2', '−14'], ['d3', '−5']],
  )
})

test('computeDailyMarks skips missing boundary when samples have a gap', () => {
  const now = Date.parse('2026-12-28T12:00:00Z')
  const resetsAt = new Date(now + (3 * DAY + 17 * HOUR)).toISOString()
  const samples: QuotaHistorySample[] = [
    { at: now - 72 * HOUR, leftPct: 95 },
    { at: now - 24 * HOUR, leftPct: 68 },
  ]
  const layout = computeDailyMarks({ samples, currentLeftPct: 57, resetsAt, now, barWidthPx: 220 })
  assert.deepEqual(
    layout.ticks.map((t) => t.day),
    [1, 3],
  )
  assert.deepEqual(
    layout.gaps.map((g) => g.label),
    ['d0', 'd3'],
  )
})

test('computeDailyMarks emits nothing without history or within 24h of reset', () => {
  const now = Date.parse('2026-12-28T12:00:00Z')
  const resetsSoon = new Date(now + (6 * DAY + 12 * HOUR)).toISOString()
  const samples: QuotaHistorySample[] = [{ at: now - 24 * HOUR, leftPct: 90 }]
  assert.deepEqual(computeDailyMarks({ samples: [], currentLeftPct: 60, resetsAt: resetsSoon, now }).ticks, [])
  assert.deepEqual(computeDailyMarks({ samples, currentLeftPct: 85, resetsAt: resetsSoon, now }).ticks, [])
})

test('tight bar keeps ticks and drops numbers before d-labels', () => {
  const now = Date.parse('2026-12-28T12:00:00Z')
  const resetsAt = new Date(now + (3 * DAY + 17 * HOUR)).toISOString()
  const samples: QuotaHistorySample[] = [
    { at: now - 72 * HOUR, leftPct: 94 },
    { at: now - 48 * HOUR, leftPct: 80 },
    { at: now - 24 * HOUR, leftPct: 66 },
  ]
  const layout = computeDailyMarks({ samples, currentLeftPct: 52, resetsAt, now, barWidthPx: 118 })
  assert.equal(layout.ticks.length, 3)
  const shownLabels = layout.gaps.filter((g) => g.showLabel).length
  const shownDeltas = layout.gaps.filter((g) => g.showDelta).length
  assert.ok(shownLabels >= shownDeltas, 'd-labels kept at least as often as delta numbers')
  assert.ok(shownLabels >= 2, 'at least two d-labels fit at 118px')
})

test('QuotaDailyMarks renders tick positions and labels in DOM', async () => {
  const now = Date.parse('2026-12-28T12:00:00Z')
  const resetsAt = new Date(now + (3 * DAY + 17 * HOUR)).toISOString()
  const samples: QuotaHistorySample[] = [
    { at: now - 72 * HOUR, leftPct: 95 },
    { at: now - 48 * HOUR, leftPct: 81 },
    { at: now - 24 * HOUR, leftPct: 68 },
  ]
  await mount(<Host samples={samples} currentLeftPct={57} resetsAt={resetsAt} now={now} width={220} />)
  const ticks = [...document.querySelectorAll<HTMLElement>('[data-daily-tick]')].map((el) => ({
    day: Number(el.dataset.dailyTick),
    left: Math.round(parseFloat(el.style.left)),
  }))
  assert.deepEqual(ticks, [
    { day: 1, left: 68 },
    { day: 2, left: 81 },
    { day: 3, left: 95 },
  ])
  const labels = [...document.querySelectorAll<HTMLElement>('[data-daily-label]')].map((el) => el.dataset.dailyLabel)
  const deltas = [...document.querySelectorAll<HTMLElement>('[data-daily-delta]')].map((el) => el.dataset.dailyDelta)
  assert.deepEqual(labels, ['d0', 'd1', 'd2', 'd3'])
  assert.deepEqual(deltas, ['−11', '−13', '−14', '−5'])
})

test('phone-width bar shows the delta numbers that fit, with no two overlapping', () => {
  const now = Date.parse('2026-12-28T12:00:00Z')
  const resetsAt = new Date(now + (3 * DAY + 17 * HOUR)).toISOString()
  const samples: QuotaHistorySample[] = [
    { at: now - 72 * HOUR, leftPct: 95 },
    { at: now - 48 * HOUR, leftPct: 81 },
    { at: now - 24 * HOUR, leftPct: 68 },
  ]
  const layout = computeDailyMarks({ samples, currentLeftPct: 57, resetsAt, now, barWidthPx: 148 })
  assert.equal(layout.gaps.length, 4)
  assert.equal(layout.gaps.filter((g) => g.showLabel).length, 3)
  assert.ok(layout.gaps.filter((g) => g.showDelta).every((g) => g.showLabel))
  const shown = layout.gaps
    .filter((g) => g.showDelta)
    .map((g) => {
      const cx = (g.centerPct / 100) * 148
      const w = g.deltaText.length * 4.9 + 2
      return [cx - w / 2, cx + w / 2]
    })
  assert.equal(shown.length, 2, 'numbers are no longer dropped wholesale on a phone; each one that fits under its label shows')
  for (let i = 1; i < shown.length; i++) assert.ok(shown[i]![0] >= shown[i - 1]![1] + 2, 'no overlap')
})

test('parseQuotaHistoryResponse maps main/seven_day week_used and fable five_used for exact key', () => {
  const parsed = parseQuotaHistoryResponse(
    {
      samples: [
        { key: 'claude', pool: 'main', five_used: 10, week_used: 32, at: '2026-12-27T12:00:00.000Z' },
        { key: 'claude', pool: 'seven_day', five_used: 0, week_used: 43, at: '2026-12-28T12:00:00.000Z' },
        { key: 'claude', pool: 'fable', five_used: 82, week_used: 0, at: '2026-12-27T12:00:00.000Z' },
        { key: 'mac/claude', pool: 'main', five_used: 5, week_used: 90, at: '2026-12-27T12:00:00.000Z' },
      ],
    },
    'claude',
  )
  assert.deepEqual(
    parsed.sevenDay.map((s) => s.leftPct),
    [68, 57],
  )
  assert.deepEqual(
    parsed.fable.map((s) => s.leftPct),
    [18],
  )
})

test('parseQuotaHistoryResponse keeps claude_gpt weekly rows as claudeGptWeekly and drops other pools', () => {
  const parsed = parseQuotaHistoryResponse(
    {
      samples: [
        { key: 'agy:ag0', pool: 'main', five_used: 0, week_used: 18, at: '2026-12-28T12:00:00.000Z' },
        { key: 'agy:ag0', pool: 'seven_day', five_used: 0, week_used: 25, at: '2026-12-28T13:00:00.000Z' },
        { key: 'agy:ag0', pool: 'claude_gpt', five_used: 40, week_used: 92, at: '2026-12-27T12:00:00.000Z' },
        { key: 'agy:ag0', pool: 'claude_gpt_seven_day', five_used: 0, week_used: 70, at: '2026-12-28T12:00:00.000Z' },
        { key: 'agy:ag0', pool: 'claude_gpt_five_hour', five_used: 12, week_used: 0, at: '2026-12-28T12:00:00.000Z' },
        { key: 'agy:ag0', pool: 'fable', five_used: 60, week_used: 0, at: '2026-12-28T12:00:00.000Z' },
        { key: 'agy:ag1', pool: 'claude_gpt', five_used: 0, week_used: 5, at: '2026-12-28T12:00:00.000Z' },
        { key: 'agy:ag0', pool: 'claude_gpt', five_used: 0, week_used: 50, at: 'not-a-date' },
      ],
    },
    'agy:ag0',
  )
  assert.deepEqual(parsed.sevenDay.map((s) => s.leftPct), [82, 75])
  assert.deepEqual(parsed.claudeGptWeekly.map((s) => s.leftPct), [8, 30])
  assert.deepEqual(parsed.fable.map((s) => s.leftPct), [40])
})

const G_POINTS: [number, number][] = [[120, 97], [96, 88], [72, 75], [48, 60], [24, 41], [1, 19]]
const C_POINTS: [number, number][] = [[144, 98], [120, 93], [96, 85], [72, 66], [48, 49], [24, 27], [1, 9]]
const samplesOf = (points: [number, number][], now: number): QuotaHistorySample[] => points.map(([h, l]) => ({ at: now - h * HOUR, leftPct: l }))
const agyWin = (remaining: number, h: number) => ({
  used_pct: 100 - remaining,
  resets_at: new Date(Date.now() + h * HOUR).toISOString(),
  low: remaining < 30,
  critical: remaining < 5,
  observed_at: null,
})

async function mountAgyPopover(agy: Record<string, unknown>): Promise<{ restore: () => void; agyRow: () => HTMLElement }> {
  resetQuotaHistoryCache()
  mockApi(sharedMock)
  const serve = globalThis.fetch
  const rowsFor = (pool: string, points: [number, number][]) =>
    points.map(([hoursAgo, left]) => ({ key: '', pool, five_used: 0, week_used: 100 - left, at: new Date(Date.now() - hoursAgo * HOUR).toISOString() }))
  const rows = [...rowsFor('seven_day', G_POINTS), ...rowsFor('claude_gpt_seven_day', C_POINTS)]
  globalThis.fetch = (async (input: string, init?: RequestInit) => {
    const url = new URL(String(input), 'http://localhost')
    if (!url.pathname.endsWith('/quota/history')) return serve(input, init)
    const key = url.searchParams.get('identity') ?? ''
    return new Response(JSON.stringify({ samples: rows.map((r) => ({ ...r, key })) }), { status: 200 })
  }) as typeof fetch
  const restore = () => {
    globalThis.fetch = serve
    resetStoreForTest()
  }
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await act(async () => {
    useStore.setState((s) => ({ localTools: { ...s.localTools, agy: { ...s.localTools.agy, logged_in: true } } }))
    useStore.setState((s) => ({
      quota: {
        ...s.quota,
        agy: {
          five_hour: agyWin(100, 4),
          seven_day: agyWin(18, 44),
          fable: null,
          argon_weekly: null,
          claude_gpt_five_hour: agyWin(100, 4),
          claude_gpt_weekly: agyWin(8, 12),
          reset_credits: null,
          limit_hit: null,
          plan: null,
          updated_at: new Date().toISOString(),
          source: 'agy-usage',
          account: null,
          host: 'local',
          stale: false,
          ...agy,
        },
      },
    }))
  })
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.agy .quota-bars-open') !== null, 'agy 額度條')
  await click(document.querySelector<HTMLElement>('.quota-hp.agy .quota-bars-open')!)
  const agyRow = () => [...document.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!
  await until(() => agyRow()?.querySelector('.quota-daily-toggle') != null, '每日用量開關')
  const toggle = () => agyRow().querySelector<HTMLButtonElement>('.quota-daily-toggle')!
  assert.equal(toggle().getAttribute('aria-expanded'), 'false', '預設收合')
  assert.match(toggle().getAttribute('aria-label') ?? '', /agy.*每日用量/i, '開關名稱帶帳號')
  assert.equal(agyRow().querySelectorAll('[data-daily-tick], [data-daily-label], [data-daily-delta], .has-daily').length, 0, '收合時沒有每日標記')
  await click(toggle())
  assert.equal(toggle().getAttribute('aria-expanded'), 'true')
  await until(() => agyRow()?.querySelector('[data-daily-tick]') != null, 'agy 7d daily marks')
  return { restore, agyRow }
}

test('agy popover draws daily marks on G 7d and C 7d only, with the daily deltas in the row title', { timeout: 30_000 }, async () => {
  const { restore, agyRow } = await mountAgyPopover({})
  try {
    const row = agyRow()
    const [gGroup, cGroup] = [...row.querySelectorAll<HTMLElement>('.quota-pool-group')]
    assert.ok(gGroup && cGroup, 'G and C pool groups render')
    const pick = (group: HTMLElement, tag: string) => [...group.querySelectorAll<HTMLElement>('.quota-pool-win')].find((r) => r.querySelector('.quota-pool-tag')?.textContent === tag)!
    const ticks = (el: Element) => el.querySelectorAll('[data-daily-tick]').length
    const gSeven = pick(gGroup!, '7d')
    const cSeven = pick(cGroup!, '7d')
    assert.ok(ticks(gSeven) > 0, 'G 7d has daily ticks')
    assert.ok(ticks(cSeven) > 0, 'C 7d has daily ticks')
    assert.equal(ticks(pick(gGroup!, '5h')), 0, 'G 5h has no daily ticks')
    assert.equal(ticks(pick(cGroup!, '5h')), 0, 'C 5h has no daily ticks')
    assert.equal(ticks(row), ticks(gSeven) + ticks(cSeven), 'no daily ticks on agy 5h, Argon or Fable')
    assert.match(gSeven.title, /d1 \u2212\d+/, 'G 7d title lists the daily deltas')
    assert.match(gSeven.getAttribute('aria-label') ?? '', /d1 \u2212\d+/, 'G 7d aria-label lists the daily deltas')
    assert.match(cSeven.title, /d1 \u2212\d+/, 'C 7d title lists the daily deltas')
    assert.doesNotMatch(pick(gGroup!, '5h').title, /d\d \u2212/, 'G 5h title has no daily deltas')
  } finally {
    restore()
  }
})

test('bucketless limit hit: G 7d and C 7d daily summaries use the zero bar, like the bar itself', { timeout: 30_000 }, async () => {
  const now = Date.now()
  const limit_hit = { message: 'hit', until: null, at: new Date(now).toISOString(), bucket: null }
  const { restore, agyRow } = await mountAgyPopover({ limit_hit })
  try {
    const [gGroup, cGroup] = [...agyRow().querySelectorAll<HTMLElement>('.quota-pool-group')]
    const pick = (group: HTMLElement, tag: string) => [...group.querySelectorAll<HTMLElement>('.quota-pool-win')].find((r) => r.querySelector('.quota-pool-tag')?.textContent === tag)!
    const gExpected = formatDailySummary(computeDailyMarks({ samples: samplesOf(G_POINTS, now), currentLeftPct: 0, resetsAt: new Date(now + 44 * HOUR).toISOString(), now }).gaps)
    const cExpected = formatDailySummary(computeDailyMarks({ samples: samplesOf(C_POINTS, now), currentLeftPct: 0, resetsAt: new Date(now + 12 * HOUR).toISOString(), now }).gaps)
    assert.ok(gExpected && cExpected, 'expected summaries are non-empty')
    assert.equal(pick(gGroup!, '7d').title, gExpected, 'G 7d summary is computed from the zero bar')
    assert.equal(pick(cGroup!, '7d').title, cExpected, 'C 7d summary is computed from the zero bar')
  } finally {
    restore()
  }
})

test('bucketless limit hit on the agy 7d PopWindow fallback: summary uses the zero bar', { timeout: 30_000 }, async () => {
  const now = Date.now()
  const limit_hit = { message: 'hit', until: null, at: new Date(now).toISOString(), bucket: null }
  const { restore, agyRow } = await mountAgyPopover({ five_hour: null, limit_hit })
  try {
    const withTicks = [...agyRow().querySelectorAll<HTMLElement>('.quota-pop-line:not(.quota-pool-win)')].filter((el) => el.querySelector('[data-daily-tick]'))
    assert.equal(withTicks.length, 1, 'only the 7d PopWindow carries daily marks')
    const expected = formatDailySummary(computeDailyMarks({ samples: samplesOf(G_POINTS, now), currentLeftPct: 0, resetsAt: new Date(now + 44 * HOUR).toISOString(), now }).gaps)
    assert.equal(withTicks[0]!.title, expected, '7d PopWindow summary is computed from the zero bar')
  } finally {
    restore()
  }
})

test('每日用量每次打開彈出層都從收合開始', { timeout: 30_000 }, async () => {
  const { restore, agyRow } = await mountAgyPopover({})
  const opener = () => document.querySelector<HTMLElement>('.quota-hp.agy .quota-bars-open')!
  try {
    await click(opener())
    await until(() => document.querySelector('.quota-pop-row') === null, '彈出層關掉')
    await click(opener())
    await until(() => agyRow()?.querySelector('.quota-daily-toggle') != null, '重新打開')
    assert.equal(agyRow().querySelector('.quota-daily-toggle')!.getAttribute('aria-expanded'), 'false')
    assert.equal(agyRow().querySelector('[data-daily-tick]'), null)
  } finally {
    restore()
  }
})

test('有歷史但沒有任何刻度可畫時不出現開關', { timeout: 30_000 }, async () => {
  const justReset = agyWin(99, 167)
  await assert.rejects(mountAgyPopover({ seven_day: justReset, claude_gpt_weekly: justReset }), /每日用量開關/)
  const agyRow = [...document.querySelectorAll('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!
  assert.ok(agyRow, '彈出層有開')
  assert.equal(agyRow.querySelector('.quota-daily-toggle'), null)
  resetStoreForTest()
})
