import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { timeMark } from '../lib/quotaTimeMark'
import { QuotaStrip } from './QuotaStrip'

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const HOUR = 3_600_000
const at = (ms: number) => new Date(Date.now() + ms).toISOString()
const win = (remaining: number, resets_at: string | null) => ({ used_pct: 100 - remaining, resets_at, low: false, critical: false, observed_at: null })

async function mountClaude(quota: Record<string, unknown>) {
  resetStoreForTest()
  const base = { reset_credits: null, limit_hit: null, plan: null, updated_at: new Date().toISOString(), stale: false, host: 'local', fable: null }
  useStore.setState({ quota: { claude: { ...base, ...quota } }, identities: [] } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp.claude') !== null, '額度格畫出來')
  return document.querySelector<HTMLElement>('.quota-hp.claude')!
}

const lefts = (root: ParentNode) => [...root.querySelectorAll<HTMLElement>('.quota-bar-mark')].map((m) => Math.round(parseFloat(m.style.left)))

test('位置＝剩餘時間占目前刻度長度：5h 與週窗（≥3d、3d、1d）', () => {
  const now = Date.parse('2026-12-25T00:00:00Z')
  const iso = (ms: number) => new Date(now + ms).toISOString()
  assert.equal(timeMark('5h', iso(HOUR), now), 20)
  for (const name of ['7d', '週', 'F', 'Ar']) {
    assert.equal(timeMark(name, iso(84 * HOUR), now), 50)
    assert.equal(timeMark(name, iso(36 * HOUR), now), 50)
    assert.equal(timeMark(name, iso(12 * HOUR), now), 50)
  }
})

test('超過窗口長度夾在 100；缺、壞、已過期的 resets_at 不畫', () => {
  const now = Date.parse('2026-12-25T00:00:00Z')
  assert.equal(timeMark('5h', new Date(now + 9 * HOUR).toISOString(), now), 100)
  for (const v of [null, undefined, '', 'nonsense', new Date(now).toISOString(), new Date(now - HOUR).toISOString()]) assert.equal(timeMark('5h', v, now), null)
})

test('額度列與點開的面板都畫標記，且在被裁切的條外面', async () => {
  const cell = await mountClaude({ five_hour: win(60, at(2.5 * HOUR)), seven_day: win(40, at(42 * HOUR)) })
  assert.deepEqual(lefts(cell), [50, 58])
  assert.equal(cell.querySelector('.q-track .quota-bar-mark'), null)
  assert.match(cell.querySelector('.quota-bars-open')!.getAttribute('aria-label')!, /5h 還有 2h30m 重置.*7d 額度，刻度 3 天，剩餘 40%，還有 1d18h 重置/)
  assert.match(cell.querySelector('.q-row')!.getAttribute('title')!, /5h 還有 2h30m 重置/)
  await click(cell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  assert.deepEqual(lefts(pop), [50, 58])
  assert.equal(pop.querySelector('.quota-bar .quota-bar-mark'), null)
})

test('沒有 resets_at、已過期、用完的列不畫', async () => {
  const cell = await mountClaude({ five_hour: win(60, null), seven_day: win(0, at(42 * HOUR)), fable: win(50, at(-HOUR)) })
  assert.deepEqual(lefts(cell), [])
  await click(cell.querySelector('.quota-bars-open')!)
  assert.deepEqual(lefts(document.querySelector<HTMLElement>('.quota-pop')!), [])
})

test('標記樣式：2px、字色、面板色外框、上下各超出 2px', () => {
  const css = readFileSync(new URL('./quotaStrip.css', import.meta.url), 'utf8')
  const rule = css.slice(css.indexOf('.quota-bar-mark {'), css.indexOf('}', css.indexOf('.quota-bar-mark {')))
  for (const part of ['top: -2px', 'bottom: -2px', 'width: 2px', 'background: var(--text)', 'box-shadow: 0 0 0 1px var(--bg-panel)']) assert.ok(rule.includes(part), part)
})
