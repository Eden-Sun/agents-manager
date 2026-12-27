import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { toKindQuota } from '../api/normalize'
import { resetStoreForTest, useStore } from '../store/store'
import { QuotaStrip } from './QuotaStrip'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const win = (used: number, hours: number) => ({ used_pct: used, resets_at: new Date(Date.now() + hours * 3600_000).toISOString() })
const base = () => ({ five_hour: win(20, 3), seven_day: win(30, 100), updated_at: new Date().toISOString(), host: 'local' })
const ratio = (value: number, low: number, high: number) => ({ value, low, high, at: new Date().toISOString() })

async function openRows(kind: string, raw: Record<string, unknown>) {
  resetStoreForTest()
  useStore.setState({ quota: { [kind]: toKindQuota(raw) }, identities: [] } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector(`.quota-hp.${kind} .quota-bars-open`) !== null, '額度列畫出來')
  await click(document.querySelector(`.quota-hp.${kind} .quota-bars-open`)!)
  await until(() => document.querySelector('.quota-row-age') !== null, '明細出現')
}

test('明細左下寫 7d 等於幾條 5h，點一下才看範圍，再點收起', async () => {
  await openRows('codex', { ...base(), week_ratio: ratio(6.52, 6.2, 6.8) })
  const button = document.querySelector<HTMLButtonElement>('.quota-week-ratio')!
  assert.equal(button.textContent, '7d ≈ 6.5 條 5h')
  assert.match(button.title, /6\.2–6\.8[\s\S]*依實際用量推算，每 10 分鐘更新/)
  assert.equal(button.parentElement?.querySelector('.quota-row-age') !== null, true, '跟更新時間同一行')
  assert.equal(document.querySelector('.quota-week-ratio-note'), null)
  await click(button)
  assert.match(document.querySelector('.quota-week-ratio-note')?.textContent ?? '', /6\.2–6\.8.*每 10 分鐘更新/)
  await click(button)
  assert.equal(document.querySelector('.quota-week-ratio-note'), null)
})

test('agy 兩池各寫一個，標 G／C；只有一池有結果就只寫那一個', async () => {
  const agy = { ...base(), claude_gpt_five_hour: win(10, 4), claude_gpt_weekly: win(12, 90), claude_gpt_week_ratio: ratio(5, 4.8, 5.3) }
  await openRows('agy', { ...agy, week_ratio: ratio(4, 3.9, 4.1) })
  assert.deepEqual([...document.querySelectorAll('.quota-week-ratio > span')].map((x) => x.textContent), ['G 7d ≈ 4.0 條 5h', 'C 7d ≈ 5.0 條 5h'])
  await unmountAll()
  await openRows('agy', agy)
  assert.equal(document.querySelector('.quota-week-ratio')?.textContent, 'C 7d ≈ 5.0 條 5h')
})

test('沒有 5h 上限的 Claude 方案：不寫比值，也沒有佔位或警告', async () => {
  await openRows('claude', { ...base(), five_hour: null })
  assert.equal(document.querySelector('.quota-week-ratio'), null)
  assert.equal(document.querySelector('.quota-row-foot'), null)
  assert.equal(document.querySelector('.quota-pop-row .warn'), null)
})

test('沒有估算或數字壞掉時什麼都不寫', async () => {
  for (const week_ratio of [undefined, null, { value: 0 }, { value: 'x' }]) {
    await openRows('codex', { ...base(), week_ratio })
    assert.equal(document.querySelector('.quota-week-ratio'), null)
    assert.ok(document.querySelector('.quota-row-age'))
    await unmountAll()
  }
})
