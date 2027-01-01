import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { useState } from 'react'
import { act, click, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock } from '../testing/sharedMock'
import { resetStoreForTest, useStore } from '../store/store'
import { setQuotaExhausted } from '../store/quotaExhausted'
import { PHONE_LANDSCAPE_QUERY } from '../hooks/useMediaQuery'
import { hiddenCells } from './quotaOverflow'
import { QuotaStrip } from './QuotaStrip'

const stripCss = await readFile(new URL('./quotaStrip.css', import.meta.url), 'utf8')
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

it('放不下時先扣 +N 的寬度，整格整格藏，後面放得下的小格照樣補上', () => {
  assert.deepEqual(hiddenCells([100, 100, 100, 50], 260, 40), [false, false, true, true])
  assert.deepEqual(hiddenCells([100, 150, 30], 200, 40), [false, true, false])
  assert.deepEqual(hiddenCells([100, 100], 120, 40), [true, true])
})

it('實機回報：露出 4 格＋「+2」時旁邊還空著 170px，放得下的那格不可以藏', () => {
  const widths = [112, 103, 117, 189, 189, 110]
  const available = 112 + 103 + 117 + 189 + 40 + 170
  assert.deepEqual(hiddenCells(widths, available, 40), [false, false, false, false, true, false])
})

it('任何寬度組合：藏起來的格子都大於剩下的空位', () => {
  const widths = [112, 56, 189, 62, 117, 55, 189, 110]
  for (let available = 41; available <= 1000; available++) {
    const hidden = hiddenCells(widths, available, 40, 4)
    const used = widths.reduce((sum, w, i) => sum + (hidden[i] ? 0 : w), 0)
    if (!hidden.includes(true)) {
      assert.ok(used <= available)
      continue
    }
    const free = available - 40 - used
    assert.ok(free >= 0, `${available}`)
    assert.ok(widths.every((w, i) => !hidden[i] || w > free), `${available}`)
  }
})

it('目前 bot 的那一格優先留下', () => {
  assert.deepEqual(hiddenCells([100, 100, 100], 250, 40, 2), [false, true, false])
})

function layout(stripWidth: number): () => void {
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
      return this.classList.contains('quota-strip') ? stripWidth : 0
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

async function mountStrip(extra: Record<string, typeof reading> = {}) {
  mockApi(sharedMock)
  resetStoreForTest()
  useStore.setState({ quota: { claude: reading, codex: reading, grok: reading, ...extra }, identities: [] } as never)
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

it('藏起來的格子內容變窄（沒有 ResizeObserver 通知）也重新量', async () => {
  const proto = HTMLElement.prototype as unknown as Record<string, unknown>
  const restore = layout(150)
  Object.defineProperty(proto, 'offsetWidth', {
    configurable: true,
    get(this: HTMLElement) {
      return this.classList.contains('quota-hp') ? (this.querySelector('.wide') ? 100 : 40) : 0
    },
  })
  try {
    await mountStrip()
    await act(async () => {
      for (const c of cells()) c.insertAdjacentHTML('beforeend', '<i class="wide"></i>')
    })
    await until(() => !noPill(), '變寬後收進 +N')
    await act(async () => {
      for (const c of cells()) c.querySelector('.wide')!.remove()
    })
    await until(() => noPill(), '變窄後全部放回來')
  } finally {
    restore()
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
    assert.equal(document.querySelector('.quota-open')!.hasAttribute('data-grow'), false)
    assert.equal(cells().filter((c) => c.hasAttribute('data-overflow')).length, 0)
    assert.match(balanceCss, /\.quota-open\[data-fit\] ~ \.quota-api-group\[data-count='4'\]\s*\{[^}]*grid-template-columns/)
  } finally {
    window.matchMedia = original
    restore()
  }
})

function hugLayout(stripWidth: () => number, apiWidth: number, cellWidths: number[]): { restore: () => void; fire: () => Promise<number> } {
  const proto = HTMLElement.prototype as unknown as Record<string, unknown>
  const saved = (['offsetWidth', 'clientWidth'] as const).map((n) => [n, Object.getOwnPropertyDescriptor(proto, n)] as const)
  const original = globalThis.ResizeObserver
  const observers = new Map<() => void, Set<Element>>()
  const cellWidth = (el: HTMLElement) => cellWidths[cells().indexOf(el)] ?? 0
  const openWidth = () =>
    cells().reduce((sum, c) => sum + (c.hasAttribute('data-overflow') ? 0 : cellWidth(c)), 0) + (noPill() ? 0 : 40)
  Object.defineProperty(proto, 'offsetWidth', {
    configurable: true,
    get(this: HTMLElement) {
      if (this.classList.contains('quota-api-group')) return apiWidth
      return this.classList.contains('quota-hp') ? cellWidth(this) : 0
    },
  })
  Object.defineProperty(proto, 'clientWidth', {
    configurable: true,
    get(this: HTMLElement) {
      if (this.classList.contains('quota-strip')) return stripWidth()
      return this.classList.contains('quota-open') ? openWidth() : 0
    },
  })
  globalThis.ResizeObserver = class {
    private readonly run: () => void
    constructor(callback: ResizeObserverCallback) {
      this.run = () => callback([], this)
    }
    observe(el: Element) {
      const seen = observers.get(this.run) ?? new Set<Element>()
      observers.set(this.run, seen.add(el))
    }
    unobserve() {}
    disconnect() {
      observers.delete(this.run)
    }
  }
  return {
    fire: async () => {
      let watched = 0
      await act(async () => {
        for (const [run, seen] of [...observers]) {
          if (seen.has(document.querySelector('.quota-strip')!)) watched++
          run()
        }
      })
      return watched
    },
    restore: () => {
      for (const [n, d] of saved) {
        if (d) Object.defineProperty(proto, n, d)
        else delete proto[n]
      }
      globalThis.ResizeObserver = original
    },
  }
}

const hiddenNow = () => cells().map((c) => c.hasAttribute('data-overflow'))

it('預算是外層寬度扣掉餘額群組；下一格太寬就收進 +N', async () => {
  let width = 2000
  const dom = hugLayout(() => width, 80, [97, 105, 118, 191])
  try {
    await mountStrip({ agy: reading })
    await until(() => cells().length === 4, '四格')
    await until(() => document.querySelectorAll('.quota-strip > .quota-api-group').length === 1, '餘額群組畫出來')
    width = 97 + 105 + 118 + 40 + 80 + 100
    await dom.fire()
    assert.deepEqual(hiddenNow(), [false, false, false, true])
    assert.equal(pill().textContent, '+1 ▾')
    width = 97 + 105 + 118 + 191 + 80 + 1
    await dom.fire()
    assert.deepEqual(hiddenNow(), [false, false, false, false])
    width -= 1
    await dom.fire()
    assert.ok(hiddenNow().includes(true))
  } finally {
    dom.restore()
  }
})

it('.quota-open 縮成剛好包住格子後，反覆調寬調窄結果只由外層寬度決定', async () => {
  let width = 1600
  const dom = hugLayout(() => width, 80, [97, 105, 118])
  try {
    await mountStrip()
    const at = new Map<number, string>()
    const widths = Array.from({ length: 26 }, (_, i) => 100 + i * 20)
    for (const w of [...widths, ...[...widths].reverse()]) {
      width = w
      assert.ok((await dom.fire()) > 0, '要觀察 .quota-strip')
      const first = hiddenNow().join()
      await dom.fire()
      await dom.fire()
      assert.equal(hiddenNow().join(), first, `${w}`)
      assert.equal(at.get(w) ?? first, first, `${w}`)
      at.set(w, first)
    }
    assert.ok(!at.get(600)!.includes('true'))
  } finally {
    dom.restore()
  }
})

function headLayout(total: () => number, cellWidths: number[], badge = 0, name = 150): () => void {
  const proto = HTMLElement.prototype as unknown as Record<string, unknown>
  const saved = (['offsetWidth', 'clientWidth'] as const).map((n) => [n, Object.getOwnPropertyDescriptor(proto, n)] as const)
  const titleWidth = (el: HTMLElement) => {
    if (el.style.width) return Number.parseFloat(el.style.width)
    return el.querySelector<HTMLElement>(':scope > .main-title-sub')?.style.display === 'none' ? name : 250
  }
  Object.defineProperty(proto, 'offsetWidth', {
    configurable: true,
    get(this: HTMLElement) {
      if (this.classList.contains('main-title')) return titleWidth(this)
      if (this.classList.contains('turn-error-badge')) return badge
      return this.classList.contains('quota-hp') ? (cellWidths[cells().indexOf(this)] ?? 0) : 0
    },
  })
  Object.defineProperty(proto, 'clientWidth', {
    configurable: true,
    get(this: HTMLElement) {
      return this.classList.contains('quota-strip') ? total() - titleWidth(document.querySelector('.main-title')!) : 0
    },
  })
  return () => {
    for (const [n, d] of saved) {
      if (d) Object.defineProperty(proto, n, d)
      else delete proto[n]
    }
  }
}

let dropStrip = () => {}

function Head() {
  const [strip, setStrip] = useState(true)
  dropStrip = () => setStrip(false)
  return (
    <div className="main-head">
      <div className="main-title">
        <div className="main-title-row">lead</div>
        <div className="main-title-sub">
          <span className="turn-error-badge">!</span>
        </div>
      </div>
      {strip ? <QuotaStrip /> : null}
    </div>
  )
}

async function mountHead(extra: Record<string, typeof reading> = {}) {
  mockApi(sharedMock)
  resetStoreForTest()
  useStore.setState({ quota: { claude: reading, codex: reading, grok: reading, ...extra }, identities: [] } as never)
  await mount(<Head />)
  const total = 3 + Object.keys(extra).length
  await until(() => cells().length === total, '額度格')
}

const head = () => document.querySelector<HTMLElement>('.main-title')!

it('名字短、第二行寬：第二行只讓出放下那一格需要的寬度', async () => {
  const restore = headLayout(() => 250 + 281, [100, 100, 100])
  try {
    await mountHead()
    assert.ok(noPill())
    assert.deepEqual(hiddenNow(), [false, false, false])
    assert.equal(head().style.width, '230px')
    assert.equal(head().hasAttribute('data-squeezed'), true)
  } finally {
    restore()
  }
})

it('讓出全部也放不下任何一格、或徽章佔著第二行：標題不縮', async () => {
  for (const [total, badge, rest] of [[250 + 150, 0, 300], [250 + 281, 250, 100]]) {
    const restore = headLayout(() => total, [100, rest, rest], badge)
    try {
      await mountHead()
      assert.ok(!noPill(), `${total}/${badge}`)
      assert.equal(head().style.width, '', `${total}/${badge}`)
      assert.equal(head().hasAttribute('data-squeezed'), false)
    } finally {
      await unmountAll()
      restore()
    }
  }
})

it('讓寬反而讓露出的格子變少時不讓', async () => {
  const restore = headLayout(() => 250 + 221, [190, 90, 90, 90], 0, 230)
  try {
    await mountHead({ agy: reading })
    assert.deepEqual(hiddenNow(), [true, false, false, true])
    assert.equal(head().style.width, '')
    assert.equal(head().hasAttribute('data-squeezed'), false)
  } finally {
    restore()
  }
})

it('額度列拿掉後，標題的寬度與記號一起還原', async () => {
  const restore = headLayout(() => 250 + 281, [100, 100, 100])
  try {
    await mountHead()
    assert.equal(head().style.width, '230px')
    await act(async () => dropStrip())
    assert.equal(head().style.width, '')
    assert.equal(head().hasAttribute('data-squeezed'), false)
  } finally {
    restore()
  }
})

const openEl = () => document.querySelector<HTMLElement>('.quota-open')!

it('中間太寬的格子收進 +N，後面放得下的窄格照原本順序露出', async () => {
  let width = 2000
  const dom = hugLayout(() => width, 80, [97, 191, 105])
  try {
    await mountStrip()
    width = 97 + 105 + 40 + 80 + 2
    await dom.fire()
    assert.deepEqual(hiddenNow(), [false, true, false])
  } finally {
    dom.restore()
  }
})

it('量寬度前先拿掉 data-grow、決定完再放回去：撐寬的格子不會回頭影響取捨', async () => {
  const proto = HTMLElement.prototype as unknown as Record<string, unknown>
  const restore = layout(100 + 100 + 100 + 2)
  Object.defineProperty(proto, 'offsetWidth', {
    configurable: true,
    get(this: HTMLElement) {
      return this.classList.contains('quota-hp') ? (this.parentElement?.hasAttribute('data-grow') ? 600 : 100) : 0
    },
  })
  try {
    await mountStrip()
    for (let i = 0; i < 3; i++) {
      await act(async () => {
        cells()[0]!.insertAdjacentHTML('beforeend', '<i></i>')
      })
      assert.ok(noPill())
      assert.deepEqual(hiddenNow(), [false, false, false])
      assert.equal(openEl().hasAttribute('data-grow'), true)
    }
  } finally {
    restore()
  }
})

it('撐滿剩餘寬度的樣式只在桌機的 data-fit 列，手機沒有', () => {
  const desktop = stripCss.slice(stripCss.lastIndexOf('@media (width > 640px)'))
  assert.match(desktop, /\.quota-strip:has\(> \.quota-open\[data-fit\]\)\s*\{\s*max-width: none;/)
  assert.match(desktop, /\.quota-open\[data-fit\]\s*\{\s*flex: 1 1 auto;/)
  assert.match(desktop, /\[data-fit\]\[data-grow\][^{]*\.q-rows\s*\{\s*grid-template-columns: max-content minmax\(34px, 1fr\)/)
  for (const block of stripCss.split('@media').filter((b) => b.startsWith(' (width <= 640px)'))) assert.doesNotMatch(block, /data-grow/)
  assert.doesNotMatch(stripCss.slice(0, stripCss.lastIndexOf('@media (width > 640px)')), /data-grow/)
})

it('撐寬的樣式對得上實際畫出來的層級：量表條往上每一層都有吃到剩餘寬度', async () => {
  const restore = layout(2000)
  try {
    mockApi(sharedMock)
    resetStoreForTest()
    useStore.setState({ quota: { claude: reading, codex: reading, grok: reading }, identities: [] } as never)
    await mount(<div className="main-head"><QuotaStrip /></div>)
    await until(() => document.querySelector('.quota-open[data-grow] .q-track') !== null, '量表條畫出來')
    const grows = [...stripCss.matchAll(/([^{}]+)\{\s*flex: 1 1 auto;\s*\}/g)].map((m) => m[1]!.trim()).find((sel) => sel.includes('[data-grow]'))!
    for (const track of document.querySelectorAll('.quota-open .q-track')) {
      const rows = track.closest('.q-rows')!
      const body = rows.parentElement!
      const button = body.parentElement!
      const stack = button.parentElement!
      assert.ok(button.matches('.quota-bars-open') && stack.matches('.q-cell-stack'), '層級是 stack > bars-open > body > rows')
      for (const el of [stack, body, rows]) assert.ok(el.matches(grows), `${el.className} 沒有撐寬`)
    }
  } finally {
    restore()
  }
})
