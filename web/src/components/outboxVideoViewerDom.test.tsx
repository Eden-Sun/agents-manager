import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { click, keydown, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { clearOutboxPreviews } from '../lib/outboxPreviewCache'
import { mergeOutboxFiles, type OutboxRow } from '../lib/outboxList'
import type { OutboxFile } from '../api'
import { PhoneOutboxTray } from './PhoneOutboxTray'
import { VideoViewer } from './VideoViewer'

const realFetch = globalThis.fetch
const realCreate = URL.createObjectURL
const realRevoke = URL.revokeObjectURL
let realMatchMedia: typeof window.matchMedia
let realAnchorClick: typeof HTMLAnchorElement.prototype.click
let realOpen: typeof window.open

let phone = true
let coarse = false
const served: Record<string, { name: string; size: number; modified: number; remaining_secs: number }[]> = {}
const blobs = new Map<string, Blob>()
const created: string[] = []
const revoked: string[] = []
let seq = 0
let opened = 0
let missingVideo = false

const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } })

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
  realAnchorClick = HTMLAnchorElement.prototype.click
  realOpen = window.open
  window.matchMedia = ((q: string) => ({
    matches: (q.includes('max-width: 640px') && phone) || (q.includes('pointer: coarse') && coarse),
    media: q,
    addEventListener() {},
    removeEventListener() {},
  })) as unknown as typeof window.matchMedia
  globalThis.fetch = ((input: string) => {
    const url = String(input)
    if (url.startsWith('blob:')) {
      const b = blobs.get(url)
      return Promise.resolve(b ? new Response(b) : new Response('{}', { status: 404 }))
    }
    if (url.includes('/outbox/file')) {
      if (missingVideo) return Promise.resolve(new Response('{}', { status: 404 }))
      return Promise.resolve(new Response(new Blob(['vid'], { type: 'video/mp4' }), { status: 200 }))
    }
    const bot = /\/bots\/(\w+)\/outbox/.exec(url)?.[1] ?? ''
    return Promise.resolve(json({ dir: '/x', reason: null, ttl_secs: 3600, kept: false, files: served[bot] ?? [] }))
  }) as typeof fetch
  URL.createObjectURL = ((b: Blob) => {
    const u = `blob:t${++seq}`
    blobs.set(u, b)
    created.push(u)
    return u
  }) as typeof URL.createObjectURL
  URL.revokeObjectURL = ((u: string) => {
    revoked.push(u)
  }) as typeof URL.revokeObjectURL
  window.open = (() => {
    opened++
    return null
  }) as typeof window.open
})

afterEach(async () => {
  await unmountAll()
  await settle()
  clearOutboxPreviews()
  phone = true
  coarse = false
  missingVideo = false
  opened = 0
  created.length = 0
  revoked.length = 0
  blobs.clear()
  delete (navigator as { share?: unknown }).share
  delete (navigator as { canShare?: unknown }).canShare
  HTMLAnchorElement.prototype.click = realAnchorClick
  try {
    localStorage.clear()
  } catch {}
  for (const k of Object.keys(served)) delete served[k]
})

after(async () => {
  globalThis.fetch = realFetch
  URL.createObjectURL = realCreate
  URL.revokeObjectURL = realRevoke
  window.matchMedia = realMatchMedia
  window.open = realOpen
  resetStoreForTest()
  await teardownDom()
})

const bots = [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }]
const clip = (): OutboxRow => mergeOutboxFiles([{ name: 'clip.mp4', size: 3, modified: 1, remainingSecs: 1800 } as OutboxFile], 'a')[0]
const video = () => document.querySelector<HTMLVideoElement>('.video-viewer video')
const shareBtn = () => document.querySelector<HTMLButtonElement>('.video-viewer-bar button[aria-label="分享 clip.mp4"]')!

test('手機：點影片列開站內播放器（playsinline、controls），不呼叫 window.open', async () => {
  served.a = [{ name: 'clip.mp4', size: 3, modified: 1, remaining_secs: 1800 }]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-list .outbox-file') !== null, '影片列出現')
  await click(document.querySelector('.phone-outbox-list .outbox-file')!)
  await until(() => video() !== null, '站內播放器出現')
  assert.equal(opened, 0, '不開新分頁')
  assert.ok(video()!.hasAttribute('controls'))
  assert.ok(video()!.hasAttribute('playsinline'))
  await until(() => video()!.getAttribute('src')?.startsWith('blob:') === true, '播放器拿到 blob 網址')
})

test('分享鈕在支援 share 的觸控裝置呼叫 navigator.share，帶 clip.mp4 與 video/mp4', async () => {
  coarse = true
  const shared: { files: File[] }[] = []
  Object.defineProperty(navigator, 'share', { configurable: true, value: async (d: { files: File[] }) => { shared.push(d) } })
  Object.defineProperty(navigator, 'canShare', { configurable: true, value: () => true })
  await mount(<VideoViewer botId="a" row={clip()} onClose={() => {}} />)
  await until(() => video() !== null, '播放器出現')
  await until(() => !shareBtn().disabled, '分享鈕可按')
  await click(shareBtn())
  assert.equal(shared.length, 1)
  assert.equal(shared[0].files[0].name, 'clip.mp4')
  assert.equal(shared[0].files[0].type, 'video/mp4')
})

test('不支援 share：分享鈕退回附件 ticket（開新分頁），不用 blob 下載', async () => {
  const downloads: string[] = []
  HTMLAnchorElement.prototype.click = function () {
    if (this.download) downloads.push(this.download)
  }
  await mount(<VideoViewer botId="a" row={clip()} onClose={() => {}} />)
  await until(() => video() !== null, '播放器出現')
  await until(() => !shareBtn().disabled, '分享鈕可按')
  await click(shareBtn())
  assert.equal(opened, 1, '開了附件 ticket 的分頁（這裡 window.open 回 null，所以被擋）')
  assert.deepEqual(downloads, [])
})

test('Escape 關閉時釋放播放器的 blob 網址', async () => {
  function Host() {
    const [open, setOpen] = useState(true)
    return open ? <VideoViewer botId="a" row={clip()} onClose={() => setOpen(false)} /> : null
  }
  await mount(<Host />)
  await until(() => video() !== null, '播放器出現')
  const playerUrl = video()!.getAttribute('src')!
  await keydown(document.querySelector('.video-viewer')!, 'Escape')
  await settle()
  assert.equal(document.querySelector('.video-viewer'), null, 'Escape 關掉檢視器')
  assert.ok(revoked.includes(playerUrl), '卸載時 revokeObjectURL 播放器網址')
})

test('讀不到影片：顯示錯誤提示，視窗仍可關閉', async () => {
  missingVideo = true
  function Host() {
    const [open, setOpen] = useState(true)
    return open ? <VideoViewer botId="a" row={clip()} onClose={() => setOpen(false)} /> : null
  }
  await mount(<Host />)
  await until(() => document.querySelector('.video-viewer [role="alert"]') !== null, '錯誤提示出現')
  assert.equal(video(), null)
  assert.equal(
    (document.querySelector<HTMLButtonElement>('.video-viewer-bar button[aria-label="分享 clip.mp4"]') ?? { disabled: true }).disabled,
    true,
    '讀不到時分享鈕停用',
  )
  await click(document.querySelector<HTMLButtonElement>('.video-viewer button[aria-label="關閉"]')!)
  assert.equal(document.querySelector('.video-viewer'), null, '關閉按鈕關掉檢視器')
})
