import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { clearOutboxPreviews } from '../lib/outboxPreviewCache'
import { isPdfFile, safariExternalUrl, shouldShareOutboxViaTicket, shouldUseOutboxTicketForPdf, type OutboxRow } from '../lib/outboxList'
import { shareOutboxFile } from '../lib/outboxShare'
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
      return Promise.resolve(new Response(new Blob(['x'], { type: 'application/pdf' }), { status: 200 }))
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

test('share helper: every file on coarse pointers uses the ticket, fine pointers keep blob share', () => {
  assert.equal(shouldShareOutboxViaTicket(), true)
  const coarse = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: false, media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  try {
    assert.equal(shouldShareOutboxViaTicket(), false)
  } finally {
    window.matchMedia = coarse
  }
})

test('分享 xlsx 與 png：coarse pointer 一律走 attachment ticket（inline=false），不抓 blob', async () => {
  fakeWindowOpen()
  listFiles = [{ name: 'budget.xlsx', size: 4096, modified: 1, remaining_secs: 1800 }]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
  await click(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!)
  await until(() => opened[0]?.replaced !== null, 'xlsx 導向 ticket URL')
  assert.equal(opened[0].replaced, '/api/outbox-ticket/tok123/budget.xlsx')
  assert.deepEqual(ticketBodies, [{ name: 'budget.xlsx', inline: false }])
  assert.deepEqual(fileFetches, [])

  opened = []
  ticketBodies = []
  const self = { name: 'chart.png', size: 1, modified: 1, remainingSecs: null }
  const png: OutboxRow = { ...self, key: 'k', copies: [self] }
  await shareOutboxFile('a', png)
  assert.equal(opened[0].replaced, '/api/outbox-ticket/tok123/chart.png')
  assert.deepEqual(ticketBodies, [{ name: 'chart.png', inline: false }])
  assert.deepEqual(fileFetches, [])
})

test('PDF 分享：一般行動瀏覽器開新分頁導向 ticket；standalone PWA 走 x-safari- 跳出到 Safari', async () => {
  fakeWindowOpen()
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
  await click(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!)
  await until(() => opened[0]?.replaced !== null, '一般瀏覽器導向 ticket URL')
  assert.equal(opened[0].replaced, '/api/outbox-ticket/tok123/report.pdf')
  assert.deepEqual(ticketBodies, [{ name: 'report.pdf', inline: false }])

  opened = []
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
    await click(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!)
    await until(() => clickedHrefs.length === 1, 'standalone PWA 走 x-safari- 跳出 Safari')
    assert.equal(opened.length, 0)
    assert.match(clickedHrefs[0], /^x-safari-https?:\/\/.*\/api\/outbox-ticket\/tok123\/report\.pdf$/)
    assert.deepEqual(ticketBodies, [
      { name: 'report.pdf', inline: false },
      { name: 'report.pdf', inline: false },
    ])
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
