import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { clearOutboxPreviews } from '../lib/outboxPreviewCache'
import { isPdfFile, useOutboxTicketForPdf } from '../lib/outboxList'
import { PhoneOutboxTray } from './PhoneOutboxTray'

const realFetch = globalThis.fetch
const realCreate = URL.createObjectURL
const realMatchMedia = window.matchMedia
const realOpen = window.open
const realIO = (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver
let fileFetches: string[] = []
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
  ;(globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = FakeIO
  ;(window as unknown as { IntersectionObserver?: unknown }).IntersectionObserver = FakeIO
  window.matchMedia = ((q: string) => ({ matches: q.includes('max-width: 640px') || q.includes('pointer: coarse'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  globalThis.fetch = ((input: string) => {
    const url = String(input)
    if (url.includes('/outbox/ticket')) return Promise.resolve(json({ url: '/api/outbox-ticket/tok123/report.pdf' }))
    if (url.includes('/outbox/file')) {
      fileFetches.push(url)
      return Promise.resolve(new Response(new Blob(['x'], { type: 'application/pdf' }), { status: 200 }))
    }
    return Promise.resolve(json({ dir: '/x', reason: null, ttl_secs: 3600, kept: false, files: [{ name: 'report.pdf', size: 2048, modified: 1, remaining_secs: 1800 }] }))
  }) as typeof fetch
  URL.createObjectURL = ((b: Blob) => `blob:${b.type || 'x'}`) as typeof URL.createObjectURL
})

afterEach(async () => {
  fileFetches = []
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

test('pdf helpers: only pdf on coarse pointers uses the ticket', () => {
  assert.equal(isPdfFile('a/b.PDF'), true)
  assert.equal(isPdfFile('a.png'), false)
  assert.equal(useOutboxTicketForPdf('report.pdf'), true)
  assert.equal(useOutboxTicketForPdf('report.txt'), false)
})

test('PDF 分享：同步開 blank window，改導 ticket URL，不抓 blob', async () => {
  fakeWindowOpen()
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
  await click(document.querySelector<HTMLButtonElement>('.outbox-share-btn')!)
  await until(() => opened[0]?.replaced !== null, '導向 ticket URL')
  assert.equal(opened[0].replaced, '/api/outbox-ticket/tok123/report.pdf')
  assert.equal(opened[0].closed, false)
  assert.deepEqual(fileFetches, [])
})

test('PDF 預覽：改導 ticket URL', async () => {
  fakeWindowOpen()
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-item') !== null, '檔案出現')
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-item .outbox-file')!)
  await until(() => opened[0]?.replaced !== null, '導向 ticket URL')
  assert.equal(opened[0].replaced, '/api/outbox-ticket/tok123/report.pdf')
})
