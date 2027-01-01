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

async function openPop(kind: 'claude' | 'codex', plan: string) {
  const now = Date.now()
  const win = (used: number, hours: number) => ({ used_pct: used, resets_at: new Date(now + hours * HOUR).toISOString(), low: false, critical: false, observed_at: null })
  resetQuotaHistoryCache()
  fakeApi(() => ({ samples: [] }))
  resetStoreForTest()
  useStore.setState({
    quota: {
      [kind]: {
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

test('claude Ultra：7d 與 Fable 列第二行寫整條金額（月費未定時沒有倍數），5h 列與額度列都沒有', async () => {
  const lines = await openPop('claude', 'Ultra')
  assert.deepEqual(worths(lines), [null, '約 4,500 美元', '約 2,040 美元'])
  const title = lines[1].querySelector('.quota-worth')?.getAttribute('title') ?? ''
  assert.match(title, /2027-01-01/)
  assert.match(title, /2027-01-04/)
  assert.equal(document.querySelectorAll('.quota-hp .quota-worth').length, 0)
})

test('codex plus：5h 與 7d 都寫金額，tooltip 只有量測日', async () => {
  const lines = await openPop('codex', 'plus')
  assert.deepEqual(worths(lines), ['約 16.5 美元', '約 103 美元'])
  const title = lines[1].querySelector('.quota-worth')?.getAttribute('title') ?? ''
  assert.match(title, /2027-01-01/)
  assert.doesNotMatch(title, /調降|null/)
})

test('有月費：7d 與 Fable 都寫倍數，codex 5h 只寫金額', async () => {
  const week = { ...quotaBarWorth('claude', 'Ultra', 'seven_day')!, monthlyFeeUsd: 300 }
  const fable = { ...quotaBarWorth('claude', 'Ultra', 'fable')!, monthlyFeeUsd: 300 }
  const codexFive = { ...quotaBarWorth('codex', 'plus', 'five_hour')!, monthlyFeeUsd: 30 }
  await mount(
    <>
      <QuotaWorthText worth={week} />
      <QuotaWorthText worth={fable} />
      <QuotaWorthText worth={codexFive} />
    </>,
  )
  assert.deepEqual([...document.querySelectorAll('.quota-worth')].map((e) => e.textContent), ['約 4,500 美元（64.3 倍）', '約 2,040 美元（29.1 倍）', '約 16.5 美元'])
})

test('沒有登記的方案與種類什麼都不顯示', async () => {
  assert.deepEqual(worths(await openPop('claude', 'other')), [null, null, null])
  await unmountAll()
  assert.deepEqual(worths(await openPop('codex', 'pro')), [null, null])
})
