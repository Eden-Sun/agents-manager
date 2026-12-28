import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { prepareLang, resetLangForTest, setLangPref } from '../lib/i18n'
import { QuotaStrip } from './QuotaStrip'

afterEach(() => {
  resetLangForTest()
  return unmountAll()
})
before(setupDom)
after(async () => {
  resetLangForTest()
  resetStoreForTest()
  await teardownDom()
})

const HOUR = 3_600_000
const DAY = 24 * HOUR
const win = (remaining: number, resets_at: string | null) => ({
  used_pct: 100 - remaining,
  resets_at,
  low: remaining <= 30,
  critical: remaining <= 5,
  observed_at: null,
})
const base = () => ({
  reset_credits: null,
  limit_hit: null,
  plan: null,
  updated_at: new Date().toISOString(),
  stale: false,
  host: 'local',
  fable: null,
})

async function mountQuotaMap(quota: Record<string, Record<string, unknown>>) {
  resetStoreForTest()
  useStore.setState({ quota, identities: [] } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp') !== null, 'quota strip mounted')
}

const stripLabels = (el: ParentNode) => [...el.querySelectorAll('.q-win')].map((n) => n.firstChild?.textContent)
const stripFills = (el: ParentNode) => [...el.querySelectorAll<HTMLElement>('.q-track em')].map((n) => parseFloat(n.style.width))
const stripMarks = (el: ParentNode) => [...el.querySelectorAll<HTMLElement>('.quota-bar-mark')].map((n) => Math.round(parseFloat(n.style.left)))
const stripNums = (el: ParentNode) => [...el.querySelectorAll('.q-num')].map((n) => n.textContent)

test('agy both pools scale to 3d and 1d in strip and popup, keeping real pct and color', async () => {
  const now = Date.now()
  const at = (ms: number) => new Date(now + ms).toISOString()
  await mountQuotaMap({
    agy: {
      ...base(),
      five_hour: win(60, at(2.5 * HOUR)),
      seven_day: win(18, at(1.5 * DAY)),
      claude_gpt_five_hour: win(80, at(4 * HOUR)),
      claude_gpt_weekly: win(10, at(12 * HOUR)),
    },
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.agy')!
  assert.deepEqual(stripLabels(cell), ['5h', '3d', '5h', '1d'])
  assert.deepEqual(stripNums(cell), ['60%', '18%', '80%', '10%'])
  assert.deepEqual(stripFills(cell), [60, 42, 80, 70])
  assert.deepEqual(stripMarks(cell), [50, 50, 80, 50])
  const rows = [...cell.querySelectorAll('.q-row')]
  assert.equal(rows[1].classList.contains('low'), true, 'real 18% stays amber even when scaled fill is 42%')
  assert.equal(rows[3].classList.contains('low'), true, 'real 10% stays amber even when scaled fill is 70%')
  assert.match(rows[1].getAttribute('title') ?? '', /7d 額度，刻度 3 天，剩餘 18%，還有 1d12h 重置/)
  assert.match(rows[3].getAttribute('title') ?? '', /7d 額度，刻度 1 天，剩餘 10%，還有 12h0m 重置/)
  const aria = cell.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? ''
  assert.match(aria, /7d 額度，刻度 3 天，剩餘 18%/)
  assert.match(aria, /7d 額度，刻度 1 天，剩餘 10%/)

  await click(cell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  const tags = [...pop.querySelectorAll('.quota-pool-tag')].map((n) => n.textContent)
  assert.deepEqual(tags, ['5h', '3d', '5h', '1d'])
  const popFills = [...pop.querySelectorAll<HTMLElement>('.quota-bar-fill')].map((n) => parseFloat(n.style.width))
  assert.deepEqual(popFills, [60, 42, 80, 70])
  assert.deepEqual(stripMarks(pop), [50, 50, 80, 50])
  const popLines = [...pop.querySelectorAll('.quota-pool-win')]
  assert.match(popLines[1].getAttribute('title') ?? '', /7d 額度，刻度 3 天，剩餘 18%/)
  assert.match(popLines[3].getAttribute('aria-label') ?? '', /7d 額度，刻度 1 天，剩餘 10%/)
})

test('codex, grok, F, cap at 100%, and missing or passed reset time', async () => {
  const now = Date.now()
  const at = (ms: number) => new Date(now + ms).toISOString()
  await mountQuotaMap({
    claude: {
      ...base(),
      five_hour: win(50, at(2.5 * HOUR)),
      seven_day: win(50, at(2 * DAY)),
      fable: win(20, at(12 * HOUR)),
    },
    codex: {
      ...base(),
      five_hour: win(40, at(2 * HOUR)),
      seven_day: win(4, at(6 * HOUR)),
    },
    grok: {
      ...base(),
      five_hour: null,
      seven_day: win(30, at(1.5 * DAY)),
    },
    'claude:cc1': {
      ...base(),
      five_hour: null,
      seven_day: win(25, null),
    },
    'claude:cc2': {
      ...base(),
      five_hour: null,
      seven_day: win(25, at(-HOUR)),
    },
  })

  const claude = document.querySelector<HTMLElement>('.quota-hp.claude')!
  assert.deepEqual(stripLabels(claude), ['5h', '3d', 'F'])
  assert.deepEqual(stripFills(claude), [50, 100, 100])
  assert.deepEqual(stripNums(claude), ['50%', '50%', '20%'])
  assert.equal(claude.querySelectorAll('.q-row')[2].classList.contains('low'), true, 'F real 20% stays amber at 100% fill')

  const codex = document.querySelector<HTMLElement>('.quota-hp.codex')!
  assert.deepEqual(stripLabels(codex), ['5h', '1d'])
  assert.deepEqual(stripFills(codex), [40, 28])
  assert.equal(codex.querySelectorAll('.q-row')[1].classList.contains('bad'), true, 'codex real 4% stays red at 28% fill')

  const grok = document.querySelector<HTMLElement>('.quota-hp.grok')!
  assert.deepEqual(stripLabels(grok), ['3d'])
  assert.deepEqual(stripFills(grok), [70])
  assert.deepEqual(stripMarks(grok), [50])

  const claudes = [...document.querySelectorAll<HTMLElement>('.quota-hp.claude')]
  assert.deepEqual(stripLabels(claudes[1]), ['7d'])
  assert.deepEqual(stripFills(claudes[1]), [25])
  assert.deepEqual(stripMarks(claudes[1]), [])

  assert.deepEqual(stripLabels(claudes[2]), ['7d'])
  assert.deepEqual(stripFills(claudes[2]), [25])
  assert.deepEqual(stripMarks(claudes[2]), [])
})

test('English tooltip and aria-label describe the scale in words', async () => {
  setLangPref('en')
  await prepareLang()
  const now = Date.now()
  await mountQuotaMap({
    codex: {
      ...base(),
      five_hour: win(60, new Date(now + 2 * HOUR).toISOString()),
      seven_day: win(12, new Date(now + 36 * HOUR).toISOString()),
    },
  })
  const cell = document.querySelector<HTMLElement>('.quota-hp.codex')!
  const rows = [...cell.querySelectorAll('.q-row')]
  assert.match(rows[1].getAttribute('title') ?? '', /7d quota, 3-day scale, 12% left, resets in 1d12h/)
  assert.match(cell.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? '', /7d quota, 3-day scale, 12% left, resets in 1d12h/)
})

test('clock crossing 3d and 1d thresholds updates label, fill, and mark live while open', async () => {
  const realNow = Date.now
  const realSetInterval = globalThis.setInterval
  const realClearInterval = globalThis.clearInterval
  let fakeNow = Date.parse('2026-12-26T00:00:00.000Z')
  const callbacks: (() => void)[] = []
  Date.now = () => fakeNow
  globalThis.setInterval = ((fn: () => void) => {
    callbacks.push(fn)
    return callbacks.length as unknown as ReturnType<typeof setInterval>
  }) as typeof setInterval
  globalThis.clearInterval = (() => {}) as typeof clearInterval
  try {
    const resetAt = new Date(fakeNow + 3 * DAY + 30_000).toISOString()
    await mountQuotaMap({
      claude: {
        ...base(),
        five_hour: null,
        seven_day: win(10, resetAt),
      },
    })
    const cell = document.querySelector<HTMLElement>('.quota-hp.claude')!
    assert.deepEqual(stripLabels(cell), ['7d'])
    assert.deepEqual(stripFills(cell), [10])
    assert.deepEqual(stripMarks(cell), [43])

    fakeNow += 60_000
    await act(async () => {
      for (const cb of callbacks) cb()
    })
    assert.deepEqual(stripLabels(cell), ['3d'])
    assert.deepEqual(stripFills(cell), [23])
    assert.deepEqual(stripMarks(cell), [100])

    fakeNow += 2 * DAY
    await act(async () => {
      for (const cb of callbacks) cb()
    })
    assert.deepEqual(stripLabels(cell), ['1d'])
    assert.deepEqual(stripFills(cell), [70])
    assert.deepEqual(stripMarks(cell), [100])
  } finally {
    Date.now = realNow
    globalThis.setInterval = realSetInterval
    globalThis.clearInterval = realClearInterval
  }
})

test('muse weekly window scales to 3d in strip and popup, and shows mu on phone while keeping Muse in title and aria-label', async () => {
  const now = Date.now()
  const at = (ms: number) => new Date(now + ms).toISOString()
  const museQuota = {
    muse: {
      ...base(),
      five_hour: win(99, at(4.5 * HOUR)),
      seven_day: win(16, at(43 * HOUR)),
    },
  }
  setLangPref('zh-TW')
  await prepareLang()
  await mountQuotaMap(museQuota)
  const desktopCell = document.querySelector<HTMLElement>('.quota-hp.muse')!
  assert.equal(desktopCell.querySelector('.quota-identity')?.textContent, 'muse')
  assert.deepEqual(stripLabels(desktopCell), ['5h', '3d'])
  assert.deepEqual(stripNums(desktopCell), ['99%', '16%'])
  assert.deepEqual(stripFills(desktopCell), [99, 37])
  assert.deepEqual(stripMarks(desktopCell), [90, 60])
  assert.equal(desktopCell.querySelectorAll('.q-row')[1].classList.contains('low'), true)
  assert.match(desktopCell.getAttribute('title') ?? '', /\bmuse\b/i)
  assert.match(desktopCell.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? '', /\bmuse\b.*7d 額度，刻度 3 天，剩餘 16%，還有 1d19h 重置/i)

  await click(desktopCell.querySelector('.quota-bars-open')!)
  const pop = document.querySelector<HTMLElement>('.quota-pop')!
  const popWins = [...pop.querySelectorAll('.quota-pop-line > .quota-win')].map((n) => n.textContent?.replace(/[⏱📅]/gu, '').trim())
  assert.deepEqual(popWins, ['5h', '3d'])
  const popFills = [...pop.querySelectorAll<HTMLElement>('.quota-bar-fill')].map((n) => parseFloat(n.style.width))
  assert.deepEqual(popFills, [99, 37])
  assert.deepEqual(stripMarks(pop), [90, 60])

  const original = window.matchMedia
  try {
    await unmountAll()
    window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
    await mountQuotaMap(museQuota)
    const phoneCell = document.querySelector<HTMLElement>('.quota-hp.muse')!
    assert.equal(phoneCell.querySelector('.quota-identity')?.textContent, 'mu')
    assert.match(phoneCell.getAttribute('title') ?? '', /\bmuse\b/i)
    assert.match(phoneCell.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? '', /\bmuse\b/i)

    await unmountAll()
    window.matchMedia = ((q: string) => ({ matches: q.includes('max-height: 500px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
    await mountQuotaMap(museQuota)
    const landscapeCell = document.querySelector<HTMLElement>('.quota-hp.muse')!
    assert.equal(landscapeCell.querySelector('.quota-identity')?.textContent, 'mu')
    assert.match(landscapeCell.getAttribute('title') ?? '', /\bmuse\b/i)
    assert.match(landscapeCell.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? '', /\bmuse\b/i)
  } finally {
    window.matchMedia = original
  }
})

test('codex shows co on phone while keeping codex in title and aria-label', async () => {
  const now = Date.now()
  const at = (ms: number) => new Date(now + ms).toISOString()
  const codexQuota = {
    codex: {
      ...base(),
      five_hour: win(40, at(2 * HOUR)),
      seven_day: win(50, at(2 * DAY)),
    },
  }
  await mountQuotaMap(codexQuota)
  const desktopCell = document.querySelector<HTMLElement>('.quota-hp.codex')!
  assert.equal(desktopCell.querySelector('.quota-identity')?.textContent, 'codex')

  const original = window.matchMedia
  try {
    await unmountAll()
    window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
    await mountQuotaMap(codexQuota)
    const phoneCell = document.querySelector<HTMLElement>('.quota-hp.codex')!
    assert.equal(phoneCell.querySelector('.quota-identity')?.textContent, 'co')
    assert.match(phoneCell.getAttribute('title') ?? '', /\bcodex\b/i)
    assert.match(phoneCell.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? '', /\bcodex\b/i)
  } finally {
    window.matchMedia = original
  }
})

test('5h under 60m shows minutes in accent colour on strip for all kinds and agy pools, keeps 5h in popup and used-up rows, and tracks live clock', async () => {
  const realNow = Date.now
  const realSetInterval = globalThis.setInterval
  const realClearInterval = globalThis.clearInterval
  let fakeNow = Date.parse('2026-12-26T00:00:00.000Z')
  const callbacks: (() => void)[] = []
  Date.now = () => fakeNow
  globalThis.setInterval = ((fn: () => void) => {
    callbacks.push(fn)
    return callbacks.length as unknown as ReturnType<typeof setInterval>
  }) as typeof setInterval
  globalThis.clearInterval = (() => {}) as typeof clearInterval
  const MIN = 60_000
  try {
    setLangPref('zh-TW')
    await prepareLang()
    const resetAt = new Date(fakeNow + 61 * MIN).toISOString()
    await mountQuotaMap({
      claude: {
        ...base(),
        five_hour: win(40, resetAt),
        seven_day: win(70, new Date(fakeNow + 5 * DAY).toISOString()),
      },
      agy: {
        ...base(),
        five_hour: win(60, new Date(fakeNow + 12 * MIN).toISOString()),
        seven_day: win(80, new Date(fakeNow + 5 * DAY).toISOString()),
        claude_gpt_five_hour: win(50, new Date(fakeNow + 18 * MIN).toISOString()),
        claude_gpt_weekly: win(90, new Date(fakeNow + 5 * DAY).toISOString()),
      },
      codex: {
        ...base(),
        five_hour: win(0, new Date(fakeNow + 15 * MIN).toISOString()),
        seven_day: win(70, new Date(fakeNow + 5 * DAY).toISOString()),
      },
    })

    const claude = document.querySelector<HTMLElement>('.quota-hp.claude')!
    const tick = async (advanceMs: number) => {
      fakeNow += advanceMs
      await act(async () => {
        for (const cb of callbacks) cb()
      })
    }

    assert.equal(stripLabels(claude)[0], '5h')
    assert.equal(claude.querySelector('.q-win.soon'), null)

    await tick(MIN)
    assert.equal(stripLabels(claude)[0], '5h')
    assert.equal(claude.querySelector('.q-win.soon'), null)

    await tick(MIN)
    assert.equal(stripLabels(claude)[0], '59m')
    assert.ok(claude.querySelector('.q-win.soon'))
    assert.match(claude.querySelector('.q-row')!.getAttribute('title') ?? '', /5h 還有 59 分重置/)
    assert.match(claude.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? '', /5h 還有 59 分重置/)

    await tick(58 * MIN)
    assert.equal(stripLabels(claude)[0], '1m')
    assert.ok(claude.querySelector('.q-win.soon'))

    await tick(MIN)
    assert.equal(stripLabels(claude)[0], '5h')
    assert.equal(claude.querySelector('.q-win.soon'), null)

    const agy = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(stripLabels(agy), ['5h', '7d', '5h', '7d'])

    await unmountAll()
    fakeNow = Date.parse('2026-12-26T00:00:00.000Z')
    await mountQuotaMap({
      agy: {
        ...base(),
        five_hour: win(60, new Date(fakeNow + 12 * MIN).toISOString()),
        seven_day: win(80, new Date(fakeNow + 5 * DAY).toISOString()),
        claude_gpt_five_hour: win(50, new Date(fakeNow + 18 * MIN).toISOString()),
        claude_gpt_weekly: win(90, new Date(fakeNow + 5 * DAY).toISOString()),
      },
      codex: {
        ...base(),
        five_hour: win(0, new Date(fakeNow + 15 * MIN).toISOString()),
        seven_day: win(70, new Date(fakeNow + 5 * DAY).toISOString()),
      },
    })
    const agy2 = document.querySelector<HTMLElement>('.quota-hp.agy')!
    assert.deepEqual(stripLabels(agy2), ['12m', '7d', '18m', '7d'])
    assert.equal(agy2.querySelectorAll('.q-win.soon').length, 2)
    assert.match(agy2.querySelectorAll('.q-row')[0].getAttribute('title') ?? '', /5h 還有 12 分重置/)
    assert.match(agy2.querySelectorAll('.q-row')[2].getAttribute('title') ?? '', /5h 還有 18 分重置/)
    assert.match(agy2.querySelector('.quota-bars-open')!.getAttribute('aria-label') ?? '', /5h 還有 12 分重置.*5h 還有 18 分重置/)

    await click(agy2.querySelector('.quota-bars-open')!)
    const pop = document.querySelector<HTMLElement>('.quota-pop')!
    const popTags = [...pop.querySelectorAll('.quota-pool-tag')].map((n) => n.textContent)
    assert.deepEqual(popTags, ['5h', '7d', '5h', '7d'])

    const codex = document.querySelector<HTMLElement>('.quota-hp.codex')!
    assert.deepEqual(stripLabels(codex), ['5h', '7d'])
    assert.equal(codex.querySelector('.q-win.soon'), null)
  } finally {
    Date.now = realNow
    globalThis.setInterval = realSetInterval
    globalThis.clearInterval = realClearInterval
  }
})


