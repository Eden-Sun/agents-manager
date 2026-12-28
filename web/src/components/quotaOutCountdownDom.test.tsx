import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock, virtualMockTime } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { setQuotaExhausted } from '../store/quotaExhausted'
import { receiveCodexReset, useCodexReset } from '../store/codexReset'
import { QuotaStrip } from './QuotaStrip'

const mock = sharedMock
type Q = Record<string, { used_pct: number; resets_at: string }>
const quotas = () => (mock as unknown as { quota: Record<string, { five_hour: Q[string]; seven_day: Q[string] }> }).quota
const at = (ms: number) => new Date(Date.now() + ms).toISOString()

async function open() {
  mockApi(mock)
  await useStore.getState().refreshState()
  await useStore.getState().loadQuota()
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp') !== null, '額度條畫出來')
}

const mini = (kind: string) => document.querySelector<HTMLElement>(`.quota-hp.exhausted-mini.${kind}`)

afterEach(async () => {
  await unmountAll()
  useCodexReset.setState({ info: null })
  localStorage.clear()
  resetStoreForTest()
})
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

virtualMockTime()

const it = (name: string, fn: () => Promise<void>) => test(name, { timeout: 30_000 }, fn)

it('codex 已用盡：小格顯示自己的倒數「用完 54m」，公告重置在倒數下一行', async () => {
  const q = quotas().codex
  const savedFive = { ...q.five_hour }
  q.five_hour = { used_pct: 100, resets_at: at(54 * 60_000) }
  try {
    await act(async () => setQuotaExhausted('local|codex|', true, 12))
    await act(async () => receiveCodexReset({
      checked_at: new Date().toISOString(), upcoming: true, last_reset_at: null, latest: null, notice: null,
      upcoming_window: { kind: 'deadline', target_at: at(839 * 60_000) },
    }, () => {}))
    await open()
    await until(() => mini('codex') !== null, 'codex 小格')
    const cell = mini('codex')!
    const usedRows = [...cell.querySelectorAll('.q-mini-rows > .q-usedup, .q-mini-rows > .q-mini-badge')]
    assert.equal(usedRows[0]?.textContent, '0% ↻54m')
    assert.match(cell.title, /5h 0% ↻54m/, '完整字眼留在 title')
    assert.equal(cell.querySelector('.q-win')?.textContent, '5h')
    const badge = cell.querySelector('.codex-reset-badge')
    assert.equal(badge?.textContent, '官方 ≤14h')
    assert.ok(usedRows[0]!.compareDocumentPosition(usedRows[1]!) & Node.DOCUMENT_POSITION_FOLLOWING, '公告行在倒數行之後')
  } finally {
    q.five_hour = savedFive
    await act(async () => setQuotaExhausted('local|codex|', false, null))
  }
})

it('沒有視窗用完時：倒數用各視窗最早的重置', async () => {
  const q = quotas()['claude:cc1']
  const savedFive = { ...q.five_hour }
  q.five_hour = { ...savedFive, resets_at: at(66 * 60_000) }
  await act(async () => setQuotaExhausted('local|claude|cc1', true, 70))
  try {
    await open()
    await until(() => mini('claude') !== null, 'cc1 小格')
    assert.equal(mini('claude')!.querySelector('.q-mini-rows .q-usedup')?.textContent, '↻1h6m')
    assert.equal(mini('claude')!.title.includes(' 0%'), false, '只有標記沒有用完時 title 不說 0%')
  } finally {
    q.five_hour = savedFive
    await act(async () => setQuotaExhausted('local|claude|cc1', false, null))
  }
})

it('多個視窗用完時：倒數用最晚的那個重置', async () => {
  const q = quotas().claude
  const savedFive = { ...q.five_hour }
  const savedSeven = { ...q.seven_day }
  q.five_hour = { used_pct: 100, resets_at: at(60 * 60_000) }
  q.seven_day = { used_pct: 100, resets_at: at(30 * 3600_000) }
  try {
    await act(async () => setQuotaExhausted('local|claude|cc0', true, 0))
    await open()
    await until(() => mini('claude') !== null, 'cc0 小格')
    assert.equal(mini('claude')!.querySelector('.q-mini-rows .q-usedup')?.textContent, '0% ↻1天6h')
  } finally {
    q.five_hour = savedFive
    q.seven_day = savedSeven
    await act(async () => setQuotaExhausted('local|claude|cc0', false, null))
  }
})

it('沒有未來的重置時刻時：小格不顯示倒數行', async () => {
  const q = quotas().codex
  const savedFive = { ...q.five_hour }
  const savedSeven = { ...q.seven_day }
  q.five_hour = { used_pct: 100, resets_at: at(-3600_000) }
  q.seven_day = { ...savedSeven, used_pct: 100, resets_at: at(-7200_000) }
  try {
    await act(async () => setQuotaExhausted('local|codex|', true, 0))
    await open()
    await until(() => mini('codex') !== null, 'codex 小格')
    assert.equal(mini('codex')!.querySelectorAll('.q-mini-rows .q-usedup').length, 0)
  } finally {
    q.five_hour = savedFive
    q.seven_day = savedSeven
    await act(async () => setQuotaExhausted('local|codex|', false, null))
  }
})

it('用完的 5h 重置已過、7d 還有未來：不把 7d 當成用完的倒數', async () => {
  const q = quotas().codex
  const savedFive = { ...q.five_hour }
  const savedSeven = { ...q.seven_day }
  q.five_hour = { used_pct: 100, resets_at: at(-3600_000) }
  q.seven_day = { used_pct: 50, resets_at: at(3 * 3600_000) }
  try {
    await act(async () => setQuotaExhausted('local|codex|', true, 50))
    await open()
    await until(() => mini('codex') !== null, 'codex 小格')
    assert.equal(mini('codex')!.querySelectorAll('.q-mini-rows .q-usedup').length, 0)
  } finally {
    q.five_hour = savedFive
    q.seven_day = savedSeven
    await act(async () => setQuotaExhausted('local|codex|', false, null))
  }
})

it('撞限窗口沒有 until：不畫自己的倒數行，另一窗用完也不例外', async () => {
  const q = quotas().codex as unknown as Record<string, unknown> & { five_hour: Q[string]; seven_day: Q[string] }
  const savedFive = { ...q.five_hour }
  const savedSeven = { ...q.seven_day }
  q.five_hour = { used_pct: 40, resets_at: at(2 * 3600_000) }
  q.seven_day = { used_pct: 100, resets_at: at(3 * 3600_000) }
  q.limit_hit = { message: 'hit', until: null, at: at(0), bucket: 'five_hour' }
  try {
    await act(async () => setQuotaExhausted('local|codex|', true, 0))
    await open()
    await until(() => mini('codex') !== null, 'codex 小格')
    assert.equal(mini('codex')!.querySelectorAll('.q-mini-rows .q-usedup').length, 0)
  } finally {
    q.five_hour = savedFive
    q.seven_day = savedSeven
    delete q.limit_hit
    await act(async () => setQuotaExhausted('local|codex|', false, null))
  }
})

for (const phone of [true, false]) {
  it(`${phone ? '手機滿 10 小時只留大單位' : '桌機保留兩個單位'}，完整字眼留在 title`, async () => {
    const original = window.matchMedia
    window.matchMedia = ((m: string) => ({ matches: phone && m.includes('max-width: 640px'), media: m, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
    const q = quotas().codex
    const savedFive = { ...q.five_hour }
    try {
      for (const [minutes, full, short] of [[10_020, '6天23h', '6天'], [1439, '23h59m', '23h'], [600, '10h0m', '10h'], [599, '9h59m', '9h59m'], [59, '59m', '59m']] as const) {
        q.five_hour = { used_pct: 100, resets_at: at(minutes * 60_000) }
        const shown = phone ? short : full
        await open()
        const row = document.querySelector('.quota-hp.codex:not(.exhausted-mini) .q-row')!
        assert.equal(row.querySelector('.q-usedup-time')?.textContent, `↻${shown}`)
        assert.ok(row.getAttribute('title')?.includes(`0% ↻${full}`))
        await act(async () => setQuotaExhausted('local|codex|', true, 12))
        await until(() => mini('codex') !== null, 'codex 小格')
        assert.equal(mini('codex')!.querySelector('.q-usedup-time')?.textContent, `↻${shown}`)
        assert.ok(mini('codex')!.title.includes(`5h 0% ↻${full}`))
        assert.ok(mini('codex')!.querySelector('button')?.getAttribute('aria-label')?.includes(`5h 0% ↻${full}`))
        await act(async () => setQuotaExhausted('local|codex|', false, null))
        await unmountAll()
      }
    } finally {
      q.five_hour = savedFive
      window.matchMedia = original
      await act(async () => setQuotaExhausted('local|codex|', false, null))
    }
  })
}

test('倒數字級：桌機 ≥11px、手機 ≥10px，且不裁切', () => {
  const css = (name: string) => readFileSync(new URL(name, import.meta.url), 'utf8')
  const rule = (text: string, selector: string) => {
    const i = text.indexOf(`${selector} {`)
    assert.ok(i >= 0, selector)
    return text.slice(i, text.indexOf('}', i))
  }
  const size = (r: string) => Number(/font-size:\s*([\d.]+)px/.exec(r)?.[1])
  const desk = rule(css('./quotaStrip.css'), '.q-usedup')
  assert.ok(size(desk) >= 11)
  assert.doesNotMatch(desk, /overflow|ellipsis/)
  assert.ok(size(rule(css('./quotaStrip.css'), '.q-mini-badge .codex-reset-badge')) >= 11)
  assert.ok(size(rule(css('./mobileQuota.css'), '.main-head .q-usedup')) >= 10)
  assert.ok(size(rule(css('./codexResetHint.css'), '.main-head .q-mini-badge .codex-reset-badge')) >= 10)
})
