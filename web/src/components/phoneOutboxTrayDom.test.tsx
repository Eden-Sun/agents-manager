import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { clearOutboxPreviews } from '../lib/outboxPreviewCache'
import { PhoneOutboxTray } from './PhoneOutboxTray'

const realFetch = globalThis.fetch
const realCreate = URL.createObjectURL
let realMatchMedia: typeof window.matchMedia
let phone = true
const served: Record<string, { name: string; size: number; modified: number; remaining_secs: number }[]> = {}

let holdVisible = false
const pending: Array<() => void> = []
const realIO = (globalThis as { IntersectionObserver?: unknown }).IntersectionObserver
let fileFetches: string[] = []
const missingFiles = new Set<string>()
class FakeIO {
  private cb: (e: Array<{ isIntersecting: boolean }>) => void
  constructor(cb: (e: Array<{ isIntersecting: boolean }>) => void) {
    this.cb = cb
  }
  observe() {
    const fire = () => this.cb([{ isIntersecting: true }])
    if (holdVisible) pending.push(fire)
    else queueMicrotask(fire)
  }
  disconnect() {}
  unobserve() {}
}

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } })

before(async () => {
  await setupDom()
  ;(globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = FakeIO
  ;(window as unknown as { IntersectionObserver?: unknown }).IntersectionObserver = FakeIO
  realMatchMedia = window.matchMedia
  window.matchMedia = ((q: string) => ({ matches: phone && q.includes('max-width: 640px'), media: q, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia
  globalThis.fetch = ((input: string) => {
    const url = String(input)
    const bot = /\/bots\/(\w+)\/outbox/.exec(url)?.[1] ?? ''
    if (url.includes('/outbox/file')) {
      fileFetches.push(url)
      if (missingFiles.has(bot)) return Promise.resolve(new Response('{}', { status: 404 }))
      return Promise.resolve(new Response(new Blob(['png'], { type: 'image/png' }), { status: 200 }))
    }
    return Promise.resolve(json({ dir: '/x', reason: null, ttl_secs: 3600, kept: false, files: served[bot] ?? [] }))
  }) as typeof fetch
  URL.createObjectURL = ((b: Blob) => `blob:${b.type || 'x'}`) as typeof URL.createObjectURL
})

afterEach(async () => {
  holdVisible = false
  pending.length = 0
  fileFetches = []
  missingFiles.clear()
  await unmountAll()
  await settle()
  clearOutboxPreviews()
  phone = true
  try {
    localStorage.clear()
  } catch {}
  for (const k of Object.keys(served)) delete served[k]
})

after(async () => {
  ;(globalThis as { IntersectionObserver?: unknown }).IntersectionObserver = realIO
  globalThis.fetch = realFetch
  URL.createObjectURL = realCreate
  window.matchMedia = realMatchMedia
  resetStoreForTest()
  await teardownDom()
})

const bots = [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }]
const file = (name: string) => ({ name, size: 2048, modified: 1, remaining_secs: 1800 })
const bar = () => document.querySelector<HTMLButtonElement>('.phone-outbox-bar')

test('有檔案：輸入框上方出現收合列，預設收合；點開出現縮圖，點縮圖開全螢幕預覽', async () => {
  served.a = [file('shot-1.png'), file('shot-2.png'), file('report.md')]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => bar() !== null, '收合列出現')
  assert.match(bar()!.textContent ?? '', /bot 給的檔案（3）/)
  assert.equal(bar()!.getAttribute('aria-expanded'), 'false', '預設收合')
  assert.equal(document.querySelector('.phone-outbox-thumbs'), null, '收合時不畫縮圖')
  assert.equal(document.querySelector('.phone-outbox-new'), null, '第一次讀到的檔不算新')

  await click(bar()!)
  assert.equal(bar()!.getAttribute('aria-expanded'), 'true')
  assert.equal(document.querySelectorAll('.phone-outbox-thumb').length, 2, '兩張圖各一個縮圖，md 沒有')
  await until(() => document.querySelectorAll('img.phone-outbox-thumb-img').length === 2, '縮圖載入成 blob')
  assert.equal(document.querySelectorAll('.phone-outbox-item').length, 1, '圖檔不列檔名，清單只剩 md')
  assert.equal(localStorage.getItem('am.phoneOutboxTray.open'), '1', '展開狀態記住')

  const thumb = document.querySelector<HTMLButtonElement>('.phone-outbox-thumb')!
  await act(() => thumb.dispatchEvent(new window.PointerEvent('pointerdown', { bubbles: true, pointerId: 1 })))
  await act(() => thumb.dispatchEvent(new window.PointerEvent('pointerup', { bubbles: true, pointerId: 1 })))
  await until(() => document.querySelector('.image-viewer img') !== null, '輕點縮圖開全螢幕放大檢視器')
  assert.equal(document.querySelector('.phone-outbox-peek'), null, '輕點不留 peek')
  await click(document.querySelector<HTMLButtonElement>('.image-viewer button[aria-label="關閉"]')!)
  assert.equal(document.querySelector('.image-viewer'), null, '關閉放大檢視器')

  await act(() => thumb.dispatchEvent(new window.PointerEvent('pointerdown', { bubbles: true, pointerId: 2 })))
  await until(() => document.querySelector('.phone-outbox-peek img') !== null, '按住時出現大圖', 1000)
  assert.equal(document.querySelector('.image-viewer'), null, '按住不開 modal')
  const second = document.querySelectorAll<HTMLButtonElement>('.phone-outbox-thumb')[1]!
  const firstAlt = document.querySelector('.phone-outbox-peek img')?.getAttribute('alt')
  const origFromPoint = document.elementFromPoint
  document.elementFromPoint = (() => second) as typeof document.elementFromPoint
  try {
    await act(() => thumb.dispatchEvent(new window.PointerEvent('pointermove', { bubbles: true, pointerId: 2, clientX: 10, clientY: 10 })))
  } finally {
    document.elementFromPoint = origFromPoint
  }
  await until(() => {
    const alt = document.querySelector('.phone-outbox-peek img')?.getAttribute('alt')
    return !!alt && alt !== firstAlt
  }, '滑到第二張時大圖換掉')
  assert.ok(second.classList.contains('peeking'), '第二張標成目前這張')
  await act(() => thumb.dispatchEvent(new window.PointerEvent('pointerup', { bubbles: true, pointerId: 2 })))
  assert.equal(document.querySelector('.phone-outbox-peek'), null, '放開就收掉')
  assert.equal(document.querySelector('.image-viewer'), null, '滑動放開不開 modal')
})

test('沒有檔案：整條不畫', async () => {
  served.a = []
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await settle()
  await settle()
  assert.equal(document.querySelector('.phone-outbox'), null)
})

test('桌面：不掛（outbox 在右側欄托盤）', async () => {
  phone = false
  served.a = [file('shot-1.png')]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await settle()
  await settle()
  assert.equal(document.querySelector('.phone-outbox'), null)
})

test('多張圖：沒進可視範圍的縮圖不抓檔，進來才抓', async () => {
  holdVisible = true
  served.a = Array.from({ length: 30 }, (_, i) => file(`p-${i}.png`))
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => bar() !== null, '收合列出現')
  await click(bar()!)
  await until(() => document.querySelectorAll('.phone-outbox-thumb').length === 30, '30 個縮圖位置')
  await settle()
  assert.equal(fileFetches.length, 0, '都還沒進可視範圍：一張都不抓')
  await act(() => pending.splice(0, 5).forEach((fire) => fire()))
  await until(() => document.querySelectorAll('img.phone-outbox-thumb-img').length === 5, '進來的 5 張才載入')
  assert.equal(fileFetches.length, 5)
})

test('合併縮圖遇到主檔 404 時用副本，開啟檢視器沿用已載入的圖', async () => {
  const owner = '01M8VGXE7BDARWAZCKPR9EQE10'
  served.a = [file('final/shot.png')]
  served[owner] = [file('render/shot.png')]
  missingFiles.add('a')
  useStore.setState({
    selectedProjectId: null,
    selectedBotId: 'a',
    bots: [...bots, { ...bots[0], id: owner, name: 'worker' }],
    messages: { a: [{ content: `outbox/${owner}/render/shot.png` }] },
  } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => bar() !== null, 'tray visible')
  await click(bar()!)
  await until(() => document.querySelector('img.phone-outbox-thumb-img') !== null, 'backup thumbnail loaded')
  assert.equal(document.querySelectorAll('.phone-outbox-thumb').length, 1)
  const thumb = document.querySelector<HTMLButtonElement>('.phone-outbox-thumb')!
  await act(() => thumb.dispatchEvent(new window.KeyboardEvent('keydown', { key: 'Enter', bubbles: true })))
  assert.ok(document.querySelector('.image-viewer img'))
  assert.deepEqual(fileFetches.map((url) => url.match(/\/bots\/(\w+)\/outbox/)?.[1]), ['a', owner])
})
