import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { click, fakeApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetQuotaHistoryCache } from '../api/quotaHistory'
import { resetStoreForTest, useStore } from '../store/store'
import { QuotaStrip } from './QuotaStrip'

const HOUR = 3_600_000

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  resetQuotaHistoryCache()
  await teardownDom()
})

async function openPop(quota: Record<string, unknown>, target = '.quota-bars-open') {
  resetQuotaHistoryCache()
  fakeApi(() => ({ samples: [] }))
  resetStoreForTest()
  useStore.setState({ quota, identities: [] } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector(target) !== null, 'quota cell rendered')
  await click(document.querySelector(target)!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover opened')
}

test('popover hides plan="other" (case-insensitive) and shows real plan pills', async () => {
  const now = Date.now()
  const win = (used: number, h: number | null) => ({
    used_pct: used,
    resets_at: h === null ? null : new Date(now + h * HOUR).toISOString(),
    low: false,
    critical: false,
    observed_at: null,
  })
  await openPop({
    'claude:cc0': {
      five_hour: win(10, 3),
      seven_day: win(40, 100),
      fable: null,
      reset_credits: null,
      limit_hit: null,
      plan: 'Ultra',
      updated_at: new Date(now).toISOString(),
      stale: false,
      host: 'local',
    },
    'claude:cc1': {
      five_hour: win(0, null),
      seven_day: win(50, 100),
      fable: null,
      reset_credits: null,
      limit_hit: null,
      plan: 'Other',
      updated_at: new Date(now - 60_000).toISOString(),
      stale: true,
      host: 'local',
    },
  })
  const rows = [...document.querySelectorAll<HTMLElement>('.quota-pop-row')]
  const cc0 = rows.find((r) => r.querySelector('.quota-name')?.textContent?.includes('cc0'))!
  const cc1 = rows.find((r) => r.querySelector('.quota-name')?.textContent?.includes('cc1'))!
  assert.equal(cc0.querySelector('.quota-plan')?.textContent, 'Ultra')
  assert.equal(cc1.querySelector('.quota-plan'), null)
  assert.equal(cc1.querySelector('.quota-stale-note'), null)
  const badge = cc1.querySelector('.quota-stale-badge')
  assert.ok(badge)
  assert.equal(badge?.textContent, '舊讀數')
  assert.match(badge?.getAttribute('title') ?? '', /上次讀數/)
  assert.ok(cc1.querySelector('.quota-row-age .quota-stale-badge'))
})

test('popover omits ↻ icon when left is null or notStarted, removes aria-hidden on pct, and moves Updated into titlebar', async () => {
  const now = Date.now()
  const win = (used: number, h: number | null) => ({
    used_pct: used,
    resets_at: h === null ? null : new Date(now + h * HOUR).toISOString(),
    low: false,
    critical: false,
    observed_at: null,
  })
  await openPop({
    claude: {
      five_hour: win(0, null),
      seven_day: win(25, 100),
      fable: null,
      reset_credits: null,
      limit_hit: null,
      plan: 'Pro',
      updated_at: new Date(now).toISOString(),
      stale: false,
      host: 'local',
    },
    agy: {
      five_hour: win(0, 5),
      seven_day: win(10, 100),
      fable: null,
      argon_weekly: null,
      claude_gpt_five_hour: win(0, null),
      claude_gpt_weekly: win(0, null),
      reset_credits: null,
      limit_hit: null,
      plan: null,
      updated_at: new Date(now).toISOString(),
      stale: false,
      host: 'local',
    },
  })
  const pop = document.querySelector('.quota-pop')!
  assert.equal(pop.querySelector('.quota-pop-foot'), null)
  assert.doesNotMatch(pop.textContent ?? '', /↻ 是距離重置還有多久/)
  const updated = pop.querySelector('.quota-pop-titlebar .quota-pop-updated')
  assert.ok(updated)
  assert.match(updated?.textContent ?? '', /更新於 \d{2}:\d{2}/)

  await unmountAll()
  await openPop({
    claude: {
      five_hour: win(0, null),
      seven_day: win(25, 100),
      fable: null,
      reset_credits: null,
      limit_hit: null,
      plan: 'Pro',
      updated_at: new Date(now - 36 * HOUR).toISOString(),
      stale: true,
      host: 'local',
    },
  })
  const oldUpdated = document.querySelector('.quota-pop .quota-pop-titlebar .quota-pop-updated')
  assert.ok(oldUpdated)
  assert.match(oldUpdated?.textContent ?? '', /更新於 \d{2}\/\d{2} \d{2}:\d{2}/)

  await unmountAll()
  await openPop({
    claude: {
      five_hour: win(0, null),
      seven_day: win(25, 100),
      fable: null,
      reset_credits: null,
      limit_hit: null,
      plan: 'Pro',
      updated_at: new Date(now).toISOString(),
      stale: false,
      host: 'local',
    },
    agy: {
      five_hour: win(0, 5),
      seven_day: win(10, 100),
      fable: null,
      argon_weekly: null,
      claude_gpt_five_hour: win(0, null),
      claude_gpt_weekly: win(0, null),
      reset_credits: null,
      limit_hit: null,
      plan: null,
      updated_at: new Date(now).toISOString(),
      stale: false,
      host: 'local',
    },
  })
  const pop2 = document.querySelector('.quota-pop')!
  const pcts = [...pop2.querySelectorAll('.quota-bar-pct')]
  assert.ok(pcts.length > 0)
  for (const pct of pcts) {
    assert.equal(pct.getAttribute('aria-hidden'), null)
  }

  const claudeRow = [...pop2.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.claude'))!
  const [fiveLine, sevenLine] = [...claudeRow.querySelectorAll<HTMLElement>('.quota-pop-line')]
  const fiveReset = fiveLine.querySelector('.quota-reset')!
  assert.equal(fiveReset.querySelector('.quota-ico'), null)
  assert.ok(fiveReset.classList.contains('empty'))
  assert.equal(fiveReset.textContent, '—')
  const sevenReset = sevenLine.querySelector('.quota-reset')!
  assert.ok(sevenReset.querySelector('.quota-ico'))
  assert.equal(sevenReset.classList.contains('empty'), false)

  const agyRow = [...pop2.querySelectorAll<HTMLElement>('.quota-pop-row')].find((r) => r.querySelector('.quota-kind.agy'))!
  const cReset = agyRow.querySelector('.quota-pool-line .quota-reset')!
  assert.equal(cReset.querySelector('.quota-ico'), null)
  assert.ok(cReset.classList.contains('empty'))
  assert.equal(cReset.textContent, '尚未開始')
})

test('CSS rules cover uniform padding-left, grid spacing, contrast, phone 2-row header, and z-index', () => {
  const stripCss = readFileSync(new URL('./quotaStrip.css', import.meta.url), 'utf8')
  const worthCss = readFileSync(new URL('./quotaWorthText.css', import.meta.url), 'utf8')
  assert.match(stripCss, /\.quota-pop-row \{[^}]*padding:\s*8px 0 8px 10px;/, 'uniform padding-left: 10px on all rows')
  assert.match(stripCss, /\.quota-pop-row\.pinned::before \{[^}]*width:\s*3px;/, '3px pinned accent bar via ::before')
  assert.match(stripCss, /\.quota-pop-line \.quota-bar-wrap\.has-daily \{[^}]*margin:\s*12px 0 11px;/, 'tightened daily margin')
  assert.match(stripCss, /\.quota-pool-group \{[^}]*gap:\s*8px;/, 'pool group gap')
  assert.match(stripCss, /\.quota-bar-daily-top,\s*\n\.quota-bar-daily-bot \{[^}]*font-size:\s*9\.5px;[^}]*font-weight:\s*600;[^}]*color:\s*var\(--q-bad\);/, 'WCAG AA daily mark contrast')
  assert.match(stripCss, /\.quota-reset \{[^}]*color:\s*var\(--text-dim\);/, 'promoted reset text color')
  assert.match(stripCss, /\.quota-reset\.empty \{[^}]*color:\s*var\(--text-faint\);/, 'faint color for empty reset')
  assert.match(worthCss, /grid-column:\s*1 \/ -1;/)
  assert.match(worthCss, /margin-top:\s*0;/)
  assert.match(worthCss, /color:\s*var\(--text-dim\);/)
  assert.match(stripCss, /body:has\(\.quota-pop\) \.notices \{\s*z-index:\s*10;\s*\}/, 'phone lowers toast layer below popover without covering confirm dialogs')
  assert.doesNotMatch(stripCss, /\.main-head:has\(\.quota-pop\)/, 'header stacking context stays below confirm-backdrop')
  assert.match(stripCss, /\.quota-pop \.quota-phone-break \{\s*display:\s*block;\s*flex-basis:\s*100%;/, 'phone 2-row header break')
})
