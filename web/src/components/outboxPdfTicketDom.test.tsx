import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { clearOutboxPreviews } from '../lib/outboxPreviewCache'
import { isPdfFile, safariExternalUrl, shouldUseOutboxTicketForPdf } from '../lib/outboxList'
import { PhoneOutboxTray } from './PhoneOutboxTray'

const realFetch = globalThis.fetch
const realCreate = URL.createObjectURL
let realMatchMedia: typeof window.matchMedia
let realOpen: typeof window.open
const realIO = (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver
let fileFetches: string[] = []
let ticketBodies: Array<{ name?: string; inline?: boolean }> = []
let listFiles = [{ name: 'report.pdf', size: 2048, modified: 1, remaining_secs: 1800 }]
let opened: Array<{ replaced: string | null; closed: boolean }> = []

class FakeIO {
  constructor(cb: (e: Array<{ isIntersecting: boolean }>) => void) {
    queueMicrotask(() => cb([{ isIntersecting: true }]))
  }
  observe() {}
  disconnect() {}
  unobserve() {}
}

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } })

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
  realOpen = window.open
  ;(globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = FakeIO
  ;(window as unknown as { IntersectionObserver?: unknown }).IntersectionObserver = FakeIO
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px') || q.includes('pointer: coarse'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  globalThis.fetch = ((input: string, init?: RequestInit) => {
    const url = String(input)
    if (url.includes('/outbox/ticket')) {
      try {
        ticketBodies.push(JSON.parse(String(init?.body ?? '{}')))
      } catch {}
      const name = ticketBodies[ticketBodies.length - 1]?.name ?? 'report.pdf'
      return Promise.resolve(json({ url: `/api/outbox-ticket/tok123/${name}` }))
    }
    if (url.includes('/outbox/file') || url.startsWith('blob:')) {
      fileFetches.push(url)
      return Promise.resolve(new Response(new Blob(['x']), { status: 200 }))
    }
    return Promise.resolve(json({ dir: '/x', reason: null, ttl_secs: 3600, kept: false, files: listFiles }))
  }) as typeof fetch
  URL.createObjectURL = ((b: Blob) => `blob:${b.type || 'x'}`) as typeof URL.createObjectURL
})

afterEach(async () => {
  fileFetches = []
  ticketBodies = []
  listFiles = [{ name: 'report.pdf', size: 2048, modified: 1, remaining_secs: 1800 }]
  opened = []
  window.open = realOpen
  await unmountAll()
  await settle()
  clearOutboxPreviews()
  try {
    localStorage.clear()
  } catch {}
})

after(async () => {
  ;(globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = realIO
  globalThis.fetch = realFetch
  URL.createObjectURL = realCreate
  window.matchMedia = realMatchMedia
  window.open = realOpen
  resetStoreForTest()
  await teardownDom()
})

const bots = [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }]

function fakeWindowOpen() {
  window.open = (() => {
    const w = {
      opener: null as unknown,
      closed: false,
      replaced: null as string | null,
      location: {
        href: '',
        replace(url: string) {
          w.replaced = url
        },
      },
      close() {
        w.closed = true
      },
    }
    opened.push(w)
    return w
  }) as unknown as typeof window.open
}

test('pdf helpers: only pdf on coarse pointers uses the ticket, safariExternalUrl rewrites scheme', () => {
  assert.equal(isPdfFile('a/b.PDF'), true)
  assert.equal(isPdfFile('a.png'), false)
  assert.equal(shouldUseOutboxTicketForPdf('report.pdf'), true)
  assert.equal(shouldUseOutboxTicketForPdf('report.txt'), false)
  assert.equal(
    safariExternalUrl('/api/outbox-ticket/tok/a.pdf', 'https://agm.example.com/bot/1'),
    'x-safari-https://agm.example.com/api/outbox-ticket/tok/a.pdf',
  )
  assert.equal(
    safariExternalUrl('/api/outbox-ticket/tok/a.pdf', 'http://127.0.0.1:7788/'),
    'x-safari-http://127.0.0.1:7788/api/outbox-ticket/tok/a.pdf',
  )
})

const shareBtnText = () => document.querySelector<HTMLButtonElement>('.outbox-share-btn')?.textContent ?? ''

test('分享 xlsx：準備好就直接 navigator.share（只帶 files），不開分頁、不走 ticket', async () => {
  fakeWindowOpen()
  const shared: Array<Record<string, unknown>> = []
  Object.defineProperty(navigator, 'share', { configurable: true, value: async (d: Record<string, unknown>) => { shared.push(d) } })
  Object.defineProperty(navigator, 'canShare', { configurable: true, value: () => true })
  try {
    listFiles = [{ name: 'budget.xlsx', size: 4096, modified: 1, remaining_secs: 1800 }]
    useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
    await mount(<PhoneOutboxTray />)
    await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
    await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
    await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
    await until(() => shareBtnText() === '分享', '預先準備完成，按鈕顯示分享')
    await click(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!)
    assert.equal(shared.length, 1)
    assert.deepEqual(Object.keys(shared[0]), ['files'])
    const [file] = shared[0].files as File[]
    assert.equal(file.name, 'budget.xlsx')
    assert.equal(file.type, 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet')
    assert.equal(opened.length, 0)
    assert.deepEqual(ticketBodies, [])
  } finally {
    delete (navigator as { share?: unknown }).share
    delete (navigator as { canShare?: unknown }).canShare
  }
})

test('分享時還在準備中：按鈕顯示準備中且停用，準備完不自動分享', async () => {
  fakeWindowOpen()
  const shared: unknown[] = []
  Object.defineProperty(navigator, 'share', { configurable: true, value: async (d: unknown) => { shared.push(d) } })
  Object.defineProperty(navigator, 'canShare', { configurable: true, value: () => true })
  let release: () => void = () => {}
  const gate = new Promise<void>((r) => { release = r })
  const realGate = globalThis.fetch
  globalThis.fetch = ((input: string, init?: RequestInit) => {
    if (String(input).includes('/outbox/file')) return gate.then(() => realGate(input, init))
    return realGate(input, init)
  }) as typeof fetch
  try {
    listFiles = [{ name: 'slow.pptx', size: 4096, modified: 1, remaining_secs: 1800 }]
    useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
    await mount(<PhoneOutboxTray />)
    await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
    await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
    await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
    await until(() => shareBtnText() === '準備中…', '按鈕顯示準備中')
    assert.equal(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!.disabled, true)
    release()
    await until(() => shareBtnText() === '分享', '準備完成顯示分享')
    assert.equal(shared.length, 0, '準備完不自動分享')
  } finally {
    globalThis.fetch = realGate
    delete (navigator as { share?: unknown }).share
    delete (navigator as { canShare?: unknown }).canShare
  }
})

test('分享 pdf：瀏覽器不能 share 檔案時，退回 attachment ticket（inline=false）開新分頁', async () => {
  fakeWindowOpen()
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
  await until(() => shareBtnText() === '分享', '準備完成')
  await click(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!)
  await until(() => opened[0]?.replaced !== null, '導向 ticket URL')
  assert.equal(opened[0].replaced, '/api/outbox-ticket/tok123/report.pdf')
  assert.deepEqual(ticketBodies, [{ name: 'report.pdf', inline: false }])
})

test('分享 pdf 退回 ticket：standalone PWA 走 x-safari- 跳出到 Safari', async () => {
  fakeWindowOpen()
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  window.matchMedia = ((q: string) => ({
    matches: q.includes('max-width: 640px') || q.includes('pointer: coarse') || q.includes('display-mode: standalone'),
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as unknown as typeof window.matchMedia
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
  await until(() => shareBtnText() === '分享', '準備完成')
  const clickedHrefs: string[] = []
  const origClick = HTMLAnchorElement.prototype.click
  HTMLAnchorElement.prototype.click = function () {
    clickedHrefs.push(this.getAttribute('href') ?? '')
  }
  try {
    await click(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!)
    await until(() => clickedHrefs.length === 1, 'standalone PWA 分享跳出 Safari')
    assert.equal(opened.length, 0)
    assert.match(clickedHrefs[0], /^x-safari-https?:\/\/.*\/api\/outbox-ticket\/tok123\/report\.pdf$/)
    assert.deepEqual(ticketBodies, [{ name: 'report.pdf', inline: false }])
  } finally {
    HTMLAnchorElement.prototype.click = origClick
  }
})

test('PDF 預覽：standalone PWA 也走 x-safari- 跳出 Safari，不開新窗卡全螢幕', async () => {
  fakeWindowOpen()
  window.matchMedia = ((q: string) => ({
    matches: q.includes('max-width: 640px') || q.includes('pointer: coarse') || q.includes('display-mode: standalone'),
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as unknown as typeof window.matchMedia
  const clickedHrefs: string[] = []
  const origClick = HTMLAnchorElement.prototype.click
  HTMLAnchorElement.prototype.click = function () {
    clickedHrefs.push(this.getAttribute('href') ?? '')
  }
  try {
    useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
    await mount(<PhoneOutboxTray />)
    await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
    await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
    await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
    await click(document.querySelector<HTMLButtonElement>('.phone-outbox-item .outbox-file')!)
    await until(() => clickedHrefs.length === 1, 'standalone PWA 預覽也跳出 Safari')
    assert.equal(opened.length, 0)
    assert.match(clickedHrefs[0], /^x-safari-https?:\/\/.*\/api\/outbox-ticket\/tok123\/report\.pdf$/)
    assert.deepEqual(ticketBodies, [{ name: 'report.pdf', inline: true }])
  } finally {
    HTMLAnchorElement.prototype.click = origClick
  }
})
