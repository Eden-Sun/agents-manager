import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from './testing/domHarness'
import { setQuotaExhausted } from './store/quotaExhausted'
import { receiveCodexReset, resetCountdown, useCodexReset } from './store/codexReset'
import { CodexResetHint } from './components/CodexResetHint'
import { QuotaStrip } from './components/QuotaStrip'
import { Notices } from './App'
import { setLangOverride } from './lib/i18n'
import { resetStoreForTest, useStore } from './store/store'
before(setupDom)
afterEach(async () => { await unmountAll(); useCodexReset.setState({ info: null }); resetStoreForTest(); setLangOverride(null); localStorage.clear() })
after(teardownDom)
function snapshot(id: string | null = 'reset:1', checked = new Date().toISOString()) {
  return { checked_at: checked, source: 'https://untrusted.example/', upcoming: false, last_reset_at: null,
    latest: null, notice: id ? { id, at: new Date().toISOString(), text: 'Global reset confirmed', url: 'javascript:alert(1)' } : null }
}
test('new announcement notifies once across state refresh, WS replay and browser reload', () => {
  const notices: string[] = []; const notify = (_kind: 'info', text: string) => notices.push(text)
  receiveCodexReset(snapshot(), notify)
  receiveCodexReset(snapshot(), notify)
  useCodexReset.setState({ info: null })
  receiveCodexReset(snapshot(), notify)
  assert.equal(notices.length, 1)
  assert.equal(notices[0], 'Codex 額度已重置')
  localStorage.setItem('am:codex-reset-notices', JSON.stringify(['reset:1', 'upcoming:seen-before-upgrade']))
  receiveCodexReset(snapshot('upcoming:seen-before-upgrade'), notify)
  assert.equal(notices.length, 1)
  receiveCodexReset(snapshot('reset:2'), notify)
  assert.equal(notices.length, 2)
  assert.equal(useCodexReset.getState().info?.source, 'https://codex-reset.com/')
})
test('notice IDs select the localized copy independently of the current forecast', () => {
  setLangOverride('en')
  const notices: string[] = []
  const notify = (_kind: 'info', text: string) => notices.push(text)
  receiveCodexReset({ ...snapshot('reset:english'), upcoming: true }, notify)
  receiveCodexReset(snapshot('upcoming:english'), notify)
  receiveCodexReset({ ...snapshot('feed-english'), upcoming: true }, notify)
  assert.deepEqual(notices, ['Codex quota has reset', 'Codex quota will reset soon', 'Codex: Global reset confirmed'])
})

test('other announcements keep the original text and both toast buttons', async () => {
  const raw = snapshot('long-announcement')
  raw.notice!.text = '新公告原文'.repeat(30)
  await mount(<Notices />)
  await act(async () => receiveCodexReset(raw, useStore.getState().notify))
  assert.equal(document.querySelector('.notice-text-clamped')?.textContent, `Codex：${raw.notice!.text}`)
  const source = document.querySelector<HTMLButtonElement>('.notice-action')!
  assert.equal(source.textContent, '查看來源')
  const close = document.querySelector<HTMLButtonElement>('.notice button[aria-label="關閉"]')!
  assert.ok(close)
  const originalOpen = window.open
  const opened: unknown[][] = []
  window.open = (...args) => { opened.push(args); return null }
  try {
    await act(async () => source.click())
    assert.deepEqual(opened, [['https://codex-reset.com/', '_blank', 'noopener,noreferrer']])
    assert.equal(document.querySelector('.notice'), null)
  } finally {
    window.open = originalOpen
  }
})

test('baseline and expired announcements are silent; fresh announcement still arrives', () => {
  let count = 0; const notify = () => { count++ }
  receiveCodexReset(snapshot(null), notify)
  receiveCodexReset(snapshot('old', new Date(Date.now() - 80 * 60_000).toISOString()), notify)
  assert.equal(count, 0)
  const oldNotice = snapshot('old'); oldNotice.notice!.at = new Date(Date.now() - 49 * 3600_000).toISOString()
  receiveCodexReset(oldNotice, notify)
  assert.equal(count, 0)
  receiveCodexReset(snapshot('old'), notify)
  assert.equal(count, 1)
  receiveCodexReset(snapshot('new'), notify)
  assert.equal(count, 2)
})
test('only a fresh official signal appears on the head; history and stale data stay in details', async () => {
  const now = Date.now()
  receiveCodexReset({ ...snapshot(null), probabilities: { rounded_24h: 99 } }, () => {})
  await mount(<><CodexResetHint now={now} /><CodexResetHint now={now} detail /></>)
  assert.equal(document.querySelector('.codex-reset-badge'), null)
  assert.match(document.querySelector('.codex-reset-detail')!.textContent!, /最近全域重置/)
  await act(async () => receiveCodexReset({ ...snapshot(null), upcoming: true }, () => {}))
  const badge = document.querySelector<HTMLAnchorElement>('.codex-reset-badge')!
  assert.match(badge.textContent!, /即將重置/)
  assert.match(badge.title, /尚未確認生效/)
  assert.equal(badge.href, 'https://codex-reset.com/')
  const detail = document.querySelector<HTMLAnchorElement>('.codex-reset-detail')!
  assert.equal(detail.querySelector('.codex-reset-announcement')?.textContent, '即將重置')
  assert.doesNotMatch(detail.textContent!, /\/status/)
  assert.match(detail.title, /尚未確認生效/)
  assert.match(detail.title, /\/status/)
  assert.match(detail.title, /codex-reset.com/)
  await act(async () => useCodexReset.setState({ info: { ...useCodexReset.getState().info!, checked_at: new Date(now - 80 * 60_000).toISOString() } }))
  assert.equal(document.querySelector('.codex-reset-badge'), null)
  assert.match(document.querySelector('.codex-reset-detail')!.textContent!, /資料過期/)
  assert.doesNotMatch(document.querySelector('.codex-reset-detail')!.textContent!, /即將/)
})
test('each Codex cell owns its badge and detail; source clicks do not open or disable quota cells', async () => {
  resetStoreForTest()
  const win = { used_pct: 20, low: false, critical: false, resets_at: new Date(Date.now() + 3600_000).toISOString(), observed_at: null }
  const quota = Object.fromEntries(['claude', 'codex', 'codex:work'].map((key) => [key, { five_hour: win, seven_day: win, fable: null, updated_at: new Date().toISOString(), stale: false, host: 'local' }]))
  useStore.setState({ quota, identities: [{ name: 'work', kind: 'codex', env: { CODEX_HOME: '/tmp/test-work' }, args: [], host: null }] } as never)
  receiveCodexReset({ ...snapshot(null), upcoming: true }, () => {})
  await mount(<QuotaStrip focusKind="codex" />)
  assert.equal(document.querySelectorAll('.quota-hp.codex .q-cell-stack > .quota-bars-open + .codex-reset-badge').length, 2)
  assert.equal(document.querySelector('.quota-hp.claude .codex-reset-badge'), null)
  assert.equal(document.querySelector('.quota-open > .codex-reset-badge'), null)
  const badge = document.querySelector<HTMLAnchorElement>('.codex-reset-badge')!
  badge.addEventListener('click', (e) => e.preventDefault())
  await act(async () => badge.click())
  assert.equal(document.querySelector('.quota-pop'), null)
  await act(async () => document.querySelector<HTMLButtonElement>('.quota-hp.codex .quota-bars-open')!.click())
  const details = document.querySelectorAll<HTMLAnchorElement>('.quota-pop .codex-reset-detail')
  assert.equal(details.length, 2)
  for (const link of details) {
    assert.ok(link.closest('.quota-pop-row')?.querySelector('.quota-kind.codex'))
    assert.equal(link.querySelector('.codex-reset-source')?.textContent, 'codex-reset.com ↗')
    link.addEventListener('click', (e) => e.preventDefault())
    await act(async () => link.click())
    assert.equal(link.closest('.quota-pop-row')!.classList.contains('off'), false)
  }
  try {
    await act(async () => setQuotaExhausted('local|codex|work', true, 80))
    assert.ok(document.querySelector('.quota-hp.codex.exhausted-mini > .quota-mini-open + .q-mini-rows > .q-mini-badge > .codex-reset-badge'))
  } finally {
    await act(async () => setQuotaExhausted('local|codex|work', false, null))
  }
  await act(async () => useCodexReset.setState({ info: { ...useCodexReset.getState().info!, upcoming: false } }))
  assert.equal(document.querySelectorAll('.codex-reset-badge').length, 0)
  assert.equal(document.querySelectorAll('.codex-reset-detail').length, 2)
  await act(async () => {
    useCodexReset.setState({ info: { ...useCodexReset.getState().info!, upcoming: true } })
    useStore.setState({ quota: { claude: quota.claude }, identities: [] } as never)
  })
  assert.equal(document.querySelector('.quota-hp.codex'), null)
  assert.equal(document.querySelector('.codex-reset-badge'), null)
  assert.equal(document.querySelector('.codex-reset-detail'), null)
})

test('short badge drops hours from two days on; a deadline rounds up', () => {
  const now = Date.parse('2026-12-26T10:01:00.000Z')
  const short = (kind: 'deadline' | 'estimate', minutes: number) => resetCountdown({ kind, target_at: new Date(now + minutes * 60_000).toISOString() }, now)?.badgeShort
  assert.equal(short('deadline', 2879), '官方 ≤48h')
  assert.equal(short('deadline', 2880), '官方 ≤2d')
  assert.equal(short('deadline', 3359), '官方 ≤3d')
  assert.equal(short('estimate', 3359), '官方 約2d')
  assert.equal(short('deadline', 0), '官方即將')
})

test('reset windows use the user zone, round up and expire without negative countdowns', async () => {
  const now = Date.parse('2026-12-26T10:01:00.000Z')
  useStore.setState({ userTimeZone: 'Asia/Taipei' })
  const raw = { ...snapshot(null, new Date(now).toISOString()), upcoming: true }
  const update = (minutes: number, kind = 'estimate') => act(async () => receiveCodexReset({
    ...raw, upcoming_window: { kind, target_at: new Date(now + minutes * 60_000).toISOString() },
  }, () => {}))
  await mount(<><CodexResetHint now={now} /><CodexResetHint now={now} detail /></>)
  const detail = () => document.querySelector('.codex-reset-announcement')?.textContent
  const badge = () => document.querySelector<HTMLAnchorElement>('.codex-reset-badge')!
  await update(839, 'deadline')
  assert.equal(detail(), '即將重置 · 最晚 14 小時後（12/27 08:00）')
  assert.equal(badge().textContent, '官方重置 ≤14h')
  assert.match(badge().title, /2026.*8:00/)
  assert.equal(badge().getAttribute('aria-label'), badge().title)
  await update(839)
  assert.equal(detail(), '即將重置 · 約 14 小時後（12/27 08:00）')
  assert.equal(badge().textContent, '官方重置 約14h')
  for (const [minutes, expected] of [[0.1, '1 分鐘'], [60, '1 小時'], [2879, '48 小時'], [2880, '2 天'], [2881, '2 天 1 小時']] as const) {
    await update(minutes)
    assert.ok(detail()?.includes(`約 ${expected}後`))
  }
  for (const [minutes, expected] of [[35.1, '36m'], [60, '1h'], [2879, '48h'], [2880, '2d'], [3359, '2d8h']] as const) {
    await update(minutes, 'deadline')
    assert.equal(badge().textContent, '官方重置 ≤' + expected)
  }
  for (const minutes of [0, -1]) {
    await update(minutes)
    assert.equal(detail(), '即將重置 · 預估時間已過，尚未確認')
    assert.equal(badge().textContent, '官方即將重置')
  }
  await update(839)
  await act(async () => receiveCodexReset(null, () => {}))
  await act(async () => receiveCodexReset({ ...raw, checked_at: new Date(now - 70 * 60_000 - 1).toISOString(), upcoming_window: { kind: 'deadline', target_at: '2026-12-27T00:00:00.000Z' } }, () => {}))
  assert.equal(badge(), null)
  assert.equal(detail(), undefined)
})

test('invalid reset windows are discarded and upcoming notices carry one countdown', () => {
  const raw = { ...snapshot('upcoming:window'), upcoming: true }
  const target_at = new Date(Date.now() + 830 * 60_000).toISOString()
  const valid = { target_at, kind: 'deadline' }
  for (const upcoming_window of [undefined, null, true, { target_at, kind: 'other' }, ...[42, {}, 'x'.repeat(500), '2026-02-31T00:00:00.000Z', new Date(Date.now() + 15 * 86400_000).toISOString()].map(target_at => ({ ...valid, target_at }))]) {
    receiveCodexReset({ ...raw, notice: null, upcoming_window }, () => {})
    assert.equal(useCodexReset.getState().info?.upcoming_window, null)
  }
  const notices: string[] = []
  for (let i = 0; i < 2; i++) receiveCodexReset({ ...raw, upcoming_window: valid }, (_, text) => notices.push(text))
  assert.equal(notices.length, 1)
  assert.match(notices[0], /^Codex 額度即將重置 · 最晚 14 小時後（/)
})

test('English reset labels distinguish deadlines and estimates with consistent units', () => {
  setLangOverride('en')
  const now = Date.now()
  for (const [minutes, short, detail] of [[36, '36m', '36m'], [1321, '23h', '23h'], [2880, '2d', '2d'], [3359, '2d8h', '2d 8h']] as const) {
    const target_at = new Date(now + minutes * 60_000).toISOString()
    const deadline = resetCountdown({ target_at, kind: 'deadline' }, now)!
    const estimate = resetCountdown({ target_at, kind: 'estimate' }, now)!
    assert.equal(deadline.badge, 'Official reset ≤' + short)
    assert.equal(estimate.badge, 'Official reset ~' + short)
    assert.ok(deadline.detail.startsWith('within ' + detail + ' (by '))
    assert.ok(estimate.detail.startsWith('in about ' + detail + ' ('))
  }
  const past = resetCountdown({ target_at: new Date(now).toISOString(), kind: 'estimate' }, now)!
  assert.equal(past.detail, 'estimated time passed, reset unconfirmed')
})
