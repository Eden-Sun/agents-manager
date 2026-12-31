import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { setQuotaExhausted } from '../store/quotaExhausted'
import { PHONE_LANDSCAPE_QUERY } from '../hooks/useMediaQuery'
import { hiddenCells } from './quotaOverflow'
import { QuotaStrip } from './QuotaStrip'

const balanceCss = await readFile(new URL('./balanceQuotaChip.css', import.meta.url), 'utf8')

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void> | void) => test(name, { timeout: 30_000 }, fn)

it('全部放得下就不藏任何格', () => {
  assert.deepEqual(hiddenCells([100, 100, 100], 300, 40), [false, false, false])
  assert.deepEqual(hiddenCells([100, 100], 0, 40), [false, false])
})

it('放不下時先扣 +N 的寬度，整格整格藏，藏了之後不再塞後面的小格', () => {
  assert.deepEqual(hiddenCells([100, 100, 100, 50], 260, 40), [false, false, true, true])
  assert.deepEqual(hiddenCells([100, 150, 30], 200, 40), [false, true, true])
  assert.deepEqual(hiddenCells([100, 100], 120, 40), [true, true])
})

it('目前 bot 的那一格優先留下', () => {
  assert.deepEqual(hiddenCells([100, 100, 100], 250, 40, 2), [false, true, false])
})

function layout(openWidth: number): () => void {
  const proto = HTMLElement.prototype as unknown as Record<string, unknown>
  const saved = (['offsetWidth', 'clientWidth'] as const).map((n) => [n, Object.getOwnPropertyDescriptor(proto, n)] as const)
  Object.defineProperty(proto, 'offsetWidth', {
    configurable: true,
    get(this: HTMLElement) {
      return this.classList.contains('quota-hp') ? 100 : 0
    },
  })
  Object.defineProperty(proto, 'clientWidth', {
    configurable: true,
    get(this: HTMLElement) {
      return this.classList.contains('quota-open') ? openWidth : 0
    },
  })
  return () => {
    for (const [n, d] of saved) {
      if (d) Object.defineProperty(proto, n, d)
      else delete proto[n]
    }
  }
}

const window_ = (used: number) => ({ used_pct: used, low: false, critical: false, resets_at: new Date(Date.now() + 3_600_000).toISOString(), observed_at: null })
const reading = { five_hour: window_(40), seven_day: window_(40), fable: null, reset_credits: null, limit_hit: null, plan: null, updated_at: new Date().toISOString(), stale: false, host: 'local' }

async function mountStrip() {
  mockApi(sharedMock)
  resetStoreForTest()
  useStore.setState({ quota: { claude: reading, codex: reading, grok: reading }, identities: [] } as never)
  await mount(<QuotaStrip />)
  await until(() => document.querySelector('.quota-hp') !== null, '額度格畫出來')
}

const cells = () => [...document.querySelectorAll<HTMLElement>('.quota-open > .quota-hp')]
const pill = () => document.querySelector<HTMLElement>('[data-k="quota-more"]')!
const noPill = () => document.querySelector('[data-k="quota-more"]') === null

it('全部放得下：沒有 +N', async () => {
  const restore = layout(2000)
  try {
    await mountStrip()
    assert.ok(noPill())
    assert.equal(cells().filter((c) => c.hasAttribute('data-overflow')).length, 0)
  } finally {
    restore()
  }
})

it('放不下：+N 的 N 等於藏起來的格數，點它打開含全部帳號的面板', async () => {
  const restore = layout(150)
  try {
    await mountStrip()
    const total = cells().length
    const hidden = cells().filter((c) => c.hasAttribute('data-overflow')).length
    assert.equal(hidden, total - 1)
    assert.equal(pill().textContent, `+${hidden} ▾`)
    assert.equal(document.querySelector('.quota-pop'), null)
    await click(pill())
    const pop = document.querySelector('.quota-pop')!
    assert.ok(pop)
    assert.equal(pop.querySelectorAll('[aria-label^="左移"]').length, total)
    await click(pill())
    assert.equal(document.querySelector('.quota-pop'), null)
  } finally {
    restore()
  }
})

it('寬度改變時重新量：放得下後 +N 消失，再變窄又出現', async () => {
  const observers = new Set<() => void>()
  const original = globalThis.ResizeObserver
  globalThis.ResizeObserver = class {
    private readonly run: () => void
    constructor(callback: ResizeObserverCallback) {
      this.run = () => callback([], this)
    }
    observe() {
      observers.add(this.run)
    }
    unobserve() {}
    disconnect() {
      observers.delete(this.run)
    }
  }
  let restore = layout(150)
  const resize = async (width: number) => {
    restore()
    restore = layout(width)
    await act(async () => {
      for (const run of [...observers]) run()
    })
  }
  try {
    await mountStrip()
    assert.ok(!noPill())
    await resize(2000)
    assert.ok(noPill())
    assert.equal(cells().filter((c) => c.hasAttribute('data-overflow')).length, 0)
    await resize(150)
    assert.ok(!noPill())
  } finally {
    restore()
    globalThis.ResizeObserver = original
  }
})

it('目前帳號標了已用盡：小格排在最後，仍留在列上不收進 +N', async () => {
  const restore = layout(150)
  try {
    await mountStrip()
    await unmountAll()
    setQuotaExhausted('local|claude|', true, 60)
    await mount(<QuotaStrip focusKind="claude" />)
    await until(() => document.querySelector('.quota-hp.exhausted-mini.claude') !== null, '小格畫出來')
    const mini = document.querySelector('.quota-hp.exhausted-mini.claude')!
    assert.equal(mini.getAttribute('data-focused'), 'true')
    assert.equal(mini.hasAttribute('data-overflow'), false)
    assert.ok(cells().filter((c) => c !== mini).every((c) => c.hasAttribute('data-overflow')))
  } finally {
    setQuotaExhausted('local|claude|', false, null)
    restore()
  }
})

it('橫放手機：不量、沒有 +N，餘額的 2x2 規則也套不到', async () => {
  const restore = layout(150)
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q === PHONE_LANDSCAPE_QUERY, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    await mountStrip()
    assert.ok(noPill())
    assert.equal(document.querySelector('.quota-open')!.hasAttribute('data-fit'), false)
    assert.equal(cells().filter((c) => c.hasAttribute('data-overflow')).length, 0)
    assert.match(balanceCss, /\.quota-open\[data-fit\] ~ \.quota-api-group\[data-count='4'\]\s*\{[^}]*grid-template-columns/)
  } finally {
    window.matchMedia = original
    restore()
  }
})
