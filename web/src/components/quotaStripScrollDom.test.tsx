import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { act, mockApi, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { sharedMock } from '../testing/sharedMock'
import { PHONE_LANDSCAPE_QUERY } from '../hooks/useMediaQuery'
import { setQuotaExhausted } from '../store/quotaExhausted'
import { resetStoreForTest, useStore } from '../store/store'
import { QuotaStrip } from './QuotaStrip'

const css = await readFile(new URL('./quotaStrip.css', import.meta.url), 'utf8')
const FADE = 10
let cellWidth = 100
let stripWidth = 1000

afterEach(unmountAll)
before(setupDom)
after(async () => {
  resetStoreForTest()
  await teardownDom()
})

const it = (name: string, fn: () => Promise<void> | void) => test(name, { timeout: 30_000 }, fn)
const window_ = { used_pct: 40, low: false, critical: false, resets_at: null, observed_at: null }
const reading = { five_hour: window_, seven_day: window_, fable: null, reset_credits: null, limit_hit: null, plan: null, updated_at: new Date().toISOString(), stale: false, host: 'local' }
const strip = () => document.querySelector<HTMLElement>('.quota-open')!
const cells = () => [...document.querySelectorAll<HTMLElement>('.quota-open > .quota-hp')]

function layout(): () => void {
  const original = HTMLElement.prototype.getBoundingClientRect
  const scroll = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollLeft')
  const widths = (['clientWidth', 'scrollWidth'] as const).map((name) => [name, Object.getOwnPropertyDescriptor(HTMLElement.prototype, name)] as const)
  const offsets = new WeakMap<Element, number>()
  Object.defineProperty(HTMLElement.prototype, 'scrollLeft', {
    configurable: true,
    get(this: HTMLElement) { return offsets.get(this) ?? 0 },
    set(this: HTMLElement, v: number) { offsets.set(this, Math.max(0, Math.min(v, this.scrollWidth - this.clientWidth))) },
  })
  Object.defineProperty(HTMLElement.prototype, 'clientWidth', { configurable: true, get(this: HTMLElement) { return this.classList.contains('quota-open') ? stripWidth : 0 } })
  Object.defineProperty(HTMLElement.prototype, 'scrollWidth', { configurable: true, get(this: HTMLElement) { return this.classList.contains('quota-open') ? Math.max(stripWidth, this.children.length * cellWidth) : 0 } })
  HTMLElement.prototype.getBoundingClientRect = function () {
    if (this.classList.contains('quota-open')) return new DOMRect(0, 0, stripWidth, 60)
    const i = this.parentElement?.classList.contains('quota-open') ? [...this.parentElement.children].indexOf(this) : -1
    return i < 0 ? new DOMRect() : new DOMRect(i * cellWidth - strip().scrollLeft, 0, cellWidth, 60)
  }
  return () => {
    HTMLElement.prototype.getBoundingClientRect = original
    for (const [name, d] of widths) {
      if (d) Object.defineProperty(HTMLElement.prototype, name, d)
      else delete (HTMLElement.prototype as unknown as Record<string, unknown>)[name]
    }
    delete (HTMLElement.prototype as unknown as Record<string, unknown>).scrollLeft
    if (scroll) Object.defineProperty(Element.prototype, 'scrollLeft', scroll)
  }
}

async function render(focusKind: 'claude' | 'codex' | 'muse') {
  mockApi(sharedMock)
  resetStoreForTest()
  useStore.setState({ quota: { claude: reading, codex: reading, grok: reading, agy: reading, muse: reading }, identities: [] } as never)
  await mount(<QuotaStrip focusKind={focusKind} />)
  await until(() => cells().length === 5, '五格畫出來')
}

function fakeObservers() {
  const targets = new Map<Element, () => void>()
  const original = globalThis.ResizeObserver
  globalThis.ResizeObserver = class {
    private readonly run: () => void
    private readonly mine = new Set<Element>()
    constructor(callback: ResizeObserverCallback) { this.run = () => callback([], this) }
    observe(el: Element) { targets.set(el, this.run); this.mine.add(el) }
    unobserve(el: Element) { targets.delete(el) }
    disconnect() { for (const el of this.mine) if (targets.get(el) === this.run) targets.delete(el) }
  }
  return {
    targets,
    resize: (el: Element) => act(async () => {
      assert.ok(targets.has(el), '這個元素有在量')
      targets.get(el)!()
    }),
    restore: () => { globalThis.ResizeObserver = original },
  }
}

const activeCell = () => document.querySelector<HTMLElement>('.quota-hp.focused')!

function assertInView(cell: HTMLElement) {
  const r = cell.getBoundingClientRect()
  const max = strip().scrollWidth - stripWidth
  const left = strip().scrollLeft > 0 ? FADE : 0
  const right = strip().scrollLeft < max ? FADE : 0
  assert.ok(r.left >= left && r.right <= stripWidth - right, `${r.left}..${r.right} / ${stripWidth}`)
}

for (const width of [150, 320, 480, 500, 2000]) {
  it(`列寬 ${width}px：沒有 +N，每格都在列上、沒有被改寬`, async () => {
    stripWidth = width
    const restore = layout()
    try {
      await render('claude')
      assert.doesNotMatch(strip().textContent ?? '', /\+\d/)
      assert.equal(document.querySelector('.quota-strip [data-k="quota-more"]'), null)
      assert.equal(cells().length, 5)
      for (const cell of cells()) {
        assert.equal(cell.getAttribute('style'), null)
        assert.equal(cell.hidden, false)
      }
      assert.equal(strip().hasAttribute('data-fade-right'), width < 500)
    } finally {
      restore()
    }
  })
}

it('放不下時使用中那格捲進畫面、不壓在淡出區，額度列變窄後仍完整可見', async () => {
  stripWidth = 1000
  const restore = layout()
  const observers = fakeObservers()
  try {
    await render('codex')
    assert.equal(strip().scrollLeft, 0)
    stripWidth = 150
    await observers.resize(strip())
    assert.ok(strip().scrollLeft > 0)
    assertInView(activeCell())
  } finally {
    observers.restore()
    restore()
  }
})

it('晚出現的更新 chip 或變寬的格子不會把使用中那格擠出畫面', async () => {
  stripWidth = 320
  const restore = layout()
  const observers = fakeObservers()
  const chip = document.createElement('span')
  try {
    await render('codex')
    await act(async () => { strip().prepend(chip) })
    await until(() => observers.targets.has(chip), '新的子元素有在量')
    assertInView(activeCell())
    cellWidth = 140
    await observers.resize(chip)
    assertInView(activeCell())
  } finally {
    cellWidth = 100
    chip.remove()
    observers.restore()
    restore()
  }
})

for (const type of ['wheel', 'touchmove', 'focusin']) {
  it(`使用者自己捲過或鍵盤移到別格（${type}）就不拉回`, async () => {
    stripWidth = 220
    const restore = layout()
    const observers = fakeObservers()
    try {
      await render('claude')
      strip().scrollLeft = 280
      await act(async () => {
        cells().at(-1)!.querySelector('button')!.dispatchEvent(new Event(type, { bubbles: true }))
      })
      await observers.resize(strip())
      assert.equal(strip().scrollLeft, 280)
    } finally {
      observers.restore()
      restore()
    }
  })
}

it('使用中那格比額度列還寬：固定對齊左緣，重量不左右跳', async () => {
  stripWidth = 80
  const restore = layout()
  const observers = fakeObservers()
  try {
    await render('codex')
    const first = strip().scrollLeft
    assert.equal(activeCell().getBoundingClientRect().left, FADE)
    await observers.resize(strip())
    assert.equal(strip().scrollLeft, first)
  } finally {
    observers.restore()
    restore()
  }
})

it('使用中帳號已用盡：排在最後的小格也捲進畫面', async () => {
  stripWidth = 220
  const restore = layout()
  try {
    setQuotaExhausted('local|claude|', true, 60)
    await render('claude')
    const mini = document.querySelector<HTMLElement>('.quota-hp.exhausted-mini.claude')!
    assert.equal(cells().at(-1), mini)
    assertInView(mini)
    await unmountAll()
    setQuotaExhausted('local|claude|', false, null)
    await render('claude')
    assert.equal(strip().scrollLeft, 0)
    await act(async () => setQuotaExhausted('local|claude|', true, 60))
    assertInView(document.querySelector<HTMLElement>('.quota-hp.exhausted-mini.claude')!)
  } finally {
    setQuotaExhausted('local|claude|', false, null)
    restore()
  }
})

it('橫放手機不帶桌機記號，桌機專屬樣式套不到', async () => {
  const original = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: q === PHONE_LANDSCAPE_QUERY, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  const observers = fakeObservers()
  try {
    await render('claude')
    assert.equal(strip().hasAttribute('data-desktop'), false)
    assert.equal(observers.targets.has(strip()), false)
  } finally {
    observers.restore()
    window.matchMedia = original
  }
})

it('樣式：格子不伸縮、列橫捲且捲軸不佔高度', () => {
  const rules = [...css.matchAll(/([^{}]+)\{([^{}]*)\}/g)].map(([, selector, body]) => ({ selector: selector!.trim(), body: body! }))
  for (const { selector, body } of rules) {
    if (!/\.quota-hp(?:\.[\w-]+|\[[^\]]+\])*$/.test(selector)) continue
    const flex = body.match(/(?:^|\s)flex:\s*([^;]+);/)?.[1]
    assert.ok(flex === undefined || flex === 'none', `${selector}: ${flex}`)
  }
  assert.doesNotMatch(css, /data-grow|data-overflow|quota-more/)
  const desktop = css.split('@media').find((b) => b.startsWith(' (width > 640px)') && b.includes('.main-head .quota-open {'))!
  assert.match(desktop, /\.main-head \.quota-open \{[^}]*overflow-x:\s*auto;/)
  assert.match(css, /\.quota-strip:has\(> \.quota-open\[data-desktop\]\) \{\s*max-width:\s*max-content;/)
  assert.match(css, /\.quota-open\[data-desktop\] \{\s*scrollbar-width:\s*none;/)
  assert.match(css, /\.quota-open\[data-desktop\]::-webkit-scrollbar \{\s*display:\s*none;/)
})
