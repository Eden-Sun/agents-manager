import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, fakeApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { resetQuotaHistoryCache } from '../api/quotaHistory'
import { quotaBarWorth } from '../lib/quotaBarWorth'
import { QuotaStrip } from './QuotaStrip'
import { QuotaWorthText } from './QuotaWorthText'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  resetQuotaHistoryCache()
  await teardownDom()
})

const HOUR = 3_600_000

async function openPop(kind: 'claude' | 'codex', plan: string, key: string = kind) {
  const now = Date.now()
  const win = (used: number, hours: number) => ({ used_pct: used, resets_at: new Date(now + hours * HOUR).toISOString(), low: false, critical: false, observed_at: null })
  resetQuotaHistoryCache()
  fakeApi(() => ({ samples: [] }))
  resetStoreForTest()
  useStore.setState({
    quota: {
      [key]: {
        five_hour: win(10, 3),
        seven_day: win(38, 162),
        fable: kind === 'claude' ? win(40, 162) : null,
        reset_credits: null,
        limit_hit: null,
        plan,
        updated_at: new Date(now).toISOString(),
        stale: false,
        host: 'local',
      },
    },
    identities: [],
  } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector(`.quota-hp.${kind} .quota-bars-open`) !== null, '額度格畫出來')
  await click(document.querySelector(`.quota-hp.${kind} .quota-bars-open`)!)
  await until(() => document.querySelector('.quota-pop .quota-pop-line') !== null, 'popover 開')
  return [...document.querySelectorAll<HTMLElement>('.quota-pop .quota-pop-line')].filter((l) => l.querySelector('.quota-bar'))
}

const worths = (lines: HTMLElement[]) => lines.map((l) => l.querySelector('.quota-worth')?.textContent ?? null)

test('claude Ultra：7d 與 Fable 列第二行寫整條金額與倍數，5h 列與額度列都沒有', async () => {
  const lines = await openPop('claude', 'Ultra')
  assert.deepEqual(worths(lines), [null, '約 4,500 美元（96.4 倍）', '約 2,040 美元（43.7 倍）'])
  const title = lines[1].querySelector('.quota-worth')?.getAttribute('title') ?? ''
  assert.match(title, /2027-01-01/)
  assert.match(title, /2027-01-04/)
  assert.equal(document.querySelectorAll('.quota-hp .quota-worth').length, 0)
})

test('codex plus：5h 只寫金額、7d 加倍數，tooltip 只有量測日', async () => {
  const lines = await openPop('codex', 'plus')
  assert.deepEqual(worths(lines), ['約 17.5 美元', '約 110 美元（23.6 倍）'])
  const title = lines[1].querySelector('.quota-worth')?.getAttribute('title') ?? ''
  assert.match(title, /2027-01-01/)
  assert.match(title, /兩台主機合計/)
  assert.doesNotMatch(title, /調降|null/)
})

test('cc1（方案 Team）：只有 7d 寫推估金額與倍數，tooltip 寫依 Ultra 比例推估', async () => {
  const lines = await openPop('claude', 'Team', 'claude:cc1')
  assert.deepEqual(worths(lines), [null, '約 450 美元（96.4 倍）', null])
  assert.match(lines[1].querySelector('.quota-worth')?.getAttribute('title') ?? '', /依 Claude Ultra 的比例推估，不是實測/)
  await unmountAll()
  assert.deepEqual(worths(await openPop('claude', 'Team', 'claude:cc2')), [null, null, null])
})

test('月費未填：只寫金額', async () => {
  await mount(<QuotaWorthText worth={{ ...quotaBarWorth('claude', 'Ultra', 'seven_day')!, monthlyFeeUsd: null }} />)
  assert.equal(document.querySelector('.quota-worth')?.textContent, '約 4,500 美元')
})

test('沒有登記的方案與種類什麼都不顯示', async () => {
  assert.deepEqual(worths(await openPop('claude', 'other')), [null, null, null])
  await unmountAll()
  assert.deepEqual(worths(await openPop('codex', 'pro')), [null, null])
})
