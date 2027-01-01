import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, fakeApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { resetQuotaHistoryCache } from '../api/quotaHistory'
import { QuotaStrip } from './QuotaStrip'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  resetQuotaHistoryCache()
  await teardownDom()
})

const HOUR = 3_600_000
const DAY = 24 * HOUR

test('面板的週列不縮放：2 天 20 小時內重置仍標 7d、畫出每日紅標，額度列照舊標 3d', async () => {
  const now = Date.now()
  const resetsAt = new Date(now + 2 * DAY + 20 * HOUR).toISOString()
  const history: { at: number; leftPct: number }[] = []
  for (let h = 99; h >= 1; h -= 3) history.push({ at: now - h * HOUR, leftPct: Math.round(70 - (99 - h) * 0.5) })
  resetQuotaHistoryCache()
  fakeApi((req) => {
    const identity = new URL(req.path, 'http://agm.local').searchParams.get('identity')
    return {
      samples: history.map((s) => ({ key: identity, pool: 'main', five_used: 0, week_used: 100 - s.leftPct, at: new Date(s.at).toISOString() })),
    }
  })
  resetStoreForTest()
  useStore.setState({
    quota: {
      claude: {
        five_hour: null,
        seven_day: { used_pct: 88, resets_at: resetsAt, low: true, critical: false, observed_at: null },
        fable: null,
        reset_credits: null,
        limit_hit: null,
        plan: null,
        updated_at: new Date(now).toISOString(),
        stale: false,
        host: 'local',
      },
    },
    identities: [],
  } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.claude') !== null, 'Claude 額度格畫出來')
  const cell = document.querySelector<HTMLElement>('.quota-hp.claude')!
  assert.equal(cell.querySelector('.q-win')?.firstChild?.textContent, '3d')
  assert.equal(cell.querySelector('.q-track em')?.getAttribute('style'), 'width: 28%;')

  await click(cell.querySelector('.quota-bars-open')!)
  await until(() => document.querySelector('.quota-pop') !== null, 'popover 開')
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  const line = [...pop.querySelectorAll<HTMLElement>('.quota-pop-line')].find((el) => el.querySelector('.quota-bar'))!
  assert.equal(line.querySelector('.quota-win')?.textContent?.replace(/[⏱📅✦]/gu, '').trim(), '7d')
  assert.equal(line.querySelector<HTMLElement>('.quota-bar-fill')?.style.width, '12%')
  assert.equal(Math.round(parseFloat(line.querySelector<HTMLElement>('.quota-bar-mark')!.style.left)), 40)
  assert.equal(line.getAttribute('title')?.includes('刻度'), false)
  await until(() => pop.querySelector('.quota-daily-toggle') !== null, '每日用量開關')
  assert.equal(line.querySelector('[data-daily-tick]'), null)
  await click(pop.querySelector('.quota-daily-toggle')!)
  await until(() => line.querySelector('[data-daily-tick]') !== null, '每日紅標畫出來')
  const ticks = [...line.querySelectorAll<HTMLElement>('[data-daily-tick]')].map((el) => Number(el.dataset.dailyTick))
  assert.deepEqual(ticks, [1, 2, 3, 4])
  assert.ok(line.querySelectorAll('[data-daily-delta]').length >= 1, 'per-day usage numbers show under the marks when they fit')
})
