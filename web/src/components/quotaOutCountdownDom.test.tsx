import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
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
    const usedRows = [...cell.querySelectorAll('.q-mini-rows .q-usedup')]
    assert.equal(usedRows[0]?.textContent, '↻54m')
    assert.match(cell.title, /5h 用完 54m/, '完整字眼留在 title')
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
  await act(async () => setQuotaExhausted('local|claude|cc1', true, 70))
  try {
    await open()
    await until(() => mini('claude') !== null, 'cc1 小格')
    assert.equal(mini('claude')!.querySelector('.q-mini-rows .q-usedup')?.textContent, '↻1h6m')
  } finally {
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
    assert.equal(mini('claude')!.querySelector('.q-mini-rows .q-usedup')?.textContent, '↻1天6h')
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
    assert.equal(mini('codex')!.querySelectorAll('.q-mini-rows .q-usedup:not(.q-mini-badge)').length, 0)
  } finally {
    q.five_hour = savedFive
    q.seven_day = savedSeven
    await act(async () => setQuotaExhausted('local|codex|', false, null))
  }
})
