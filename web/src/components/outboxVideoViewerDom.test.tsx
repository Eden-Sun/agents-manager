import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { useState } from 'react'
import { act, click, keydown, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { clearOutboxPreviews } from '../lib/outboxPreviewCache'
import { mergeOutboxFiles, type OutboxRow } from '../lib/outboxList'
import type { OutboxFile } from '../api'
import { OutboxFiles } from './OutboxFiles'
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
let hang = false
let aborted = 0
let popup: { doc: Document | null; closed: number } | null = null
const tickets: unknown[] = []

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
  globalThis.fetch = ((input: string, init?: RequestInit) => {
    const url = String(input)
    if (url.startsWith('blob:')) {
      const b = blobs.get(url)
      return Promise.resolve(b ? new Response(b) : new Response('{}', { status: 404 }))
    }
    if (url.includes('/outbox/file')) {
      if (missingVideo) return Promise.resolve(new Response('{}', { status: 404 }))
      if (hang) {
        return new Promise<Response>((_, reject) => {
          init?.signal?.addEventListener('abort', () => {
            aborted++
            reject(new DOMException('aborted', 'AbortError'))
          })
        })
      }
      return Promise.resolve(new Response(new Blob(['vid'], { type: 'video/mp4' }), { status: 200 }))
    }
    if (url.includes('/outbox/ticket')) {
      const body = JSON.parse(String(init?.body)) as { name: string; inline?: boolean }
      tickets.push(body)
      return Promise.resolve(json({ url: `/api/outbox-ticket/tok/${encodeURIComponent(body.name)}` }))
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
    if (!popup) return null
    const target = popup
    target.doc = document.implementation.createHTMLDocument('')
    return { document: target.doc, close: () => target.closed++ }
  }) as unknown as typeof window.open
})

afterEach(async () => {
  await unmountAll()
  await settle()
  clearOutboxPreviews()
  phone = true
  coarse = false
  missingVideo = false
  hang = false
  aborted = 0
  popup = null
  tickets.length = 0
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
  assert.equal(video()!.getAttribute('src'), TICKET, '直接從 ticket 網址串流，不先整檔下載')
  assert.deepEqual(created, [])
})

test('分享鈕在支援 share 的觸控裝置呼叫 navigator.share，帶 clip.mp4 與 video/mp4', async () => {
  coarse = true
  const shared: { files: File[] }[] = []
  Object.defineProperty(navigator, 'share', { configurable: true, value: async (d: { files: File[] }) => { shared.push(d) } })
  Object.defineProperty(navigator, 'canShare', { configurable: true, value: () => true })
  await mount(<VideoViewer botId="a" row={clip()} onClose={() => {}} />)
  await until(() => video() !== null, '播放器出現')
  await until(() => !shareBtn().disabled, '分享鈕可按')
  assert.deepEqual(created, [], '按分享之前不抓整檔')
  await click(shareBtn())
  await until(() => shared.length === 1, '抓完整檔後分享')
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
  await playbackError()
  await until(() => video()?.getAttribute('src')?.startsWith('blob:') === true, '串流失敗後改用 blob')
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
  await until(() => video() !== null, '播放器出現')
  await playbackError()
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

const popped = () => popup?.doc?.querySelector('video') ?? null
const TICKET = '/api/outbox-ticket/tok/clip.mp4'
const playbackError = () => act(() => void video()!.dispatchEvent(new Event('error')))
const windowBtn = (scope: string) => document.querySelector<HTMLButtonElement>(`${scope} button[aria-label="開新視窗播放 clip.mp4"]`)!

test('讀取中關閉檢視器會中止下載；開新視窗鈕讀取中可按，走 inline ticket', async () => {
  hang = true
  popup = { doc: null, closed: 0 }
  const Host = () => {
    const [open, setOpen] = useState(true)
    return open ? <VideoViewer botId="a" row={clip()} onClose={() => setOpen(false)} /> : null
  }
  await mount(<Host />)
  await until(() => video() !== null, '播放器出現')
  await playbackError()
  await until(() => document.querySelector('.video-viewer [role="status"]') !== null, '讀取中')
  assert.equal(windowBtn('.video-viewer-bar').disabled, false)
  await click(windowBtn('.video-viewer-bar'))
  await until(() => popped() !== null, '新視窗裡出現播放器')
  assert.ok(popped()!.src.endsWith('/api/outbox-ticket/tok/clip.mp4'))
  assert.ok(popped()!.controls)
  assert.equal(popup.doc!.title, 'clip.mp4')
  assert.deepEqual(tickets, [{ name: 'clip.mp4', inline: true }, { name: 'clip.mp4', inline: true }])
  assert.equal(aborted, 0)
  await keydown(document.querySelector('.video-viewer')!, 'Escape')
  await until(() => document.querySelector('.video-viewer') === null, '讀取中也關得掉')
  await until(() => aborted === 1, '下載被中止')
})

test('手機影片列的開新視窗鈕不開站內播放器；被擋時提示', async () => {
  served.a = [{ name: 'clip.mp4', size: 3, modified: 1, remaining_secs: 1800 }]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots, notices: [] } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector('.phone-outbox-bar')!)
  await until(() => windowBtn('.phone-outbox-item') !== null, '開新視窗鈕出現')
  popup = { doc: null, closed: 0 }
  await click(windowBtn('.phone-outbox-item'))
  await until(() => popped() !== null, '新視窗裡出現播放器')
  assert.equal(document.querySelector('.video-viewer'), null)
  popup = null
  await click(windowBtn('.phone-outbox-item'))
  await until(() => useStore.getState().notices.some((x) => x.text === '瀏覽器擋了彈出視窗'), '彈出視窗被擋的提示')
})

test('ticket 過期後播放出錯：換一張新 ticket 接著原位置播，不改抓整檔', async () => {
  const realNow = Date.now
  try {
    await mount(<VideoViewer botId="a" row={clip()} onClose={() => {}} />)
    await until(() => video() !== null, '播放器出現')
    const first = video()!
    first.currentTime = 42
    const base = realNow()
    Date.now = () => base + 101_000
    await playbackError()
    await until(() => video() !== null && tickets.length === 2, '拿了第二張 ticket')
    assert.equal(video()!.getAttribute('src'), TICKET)
    assert.deepEqual(created, [])
    await act(() => void video()!.dispatchEvent(new Event('loadedmetadata')))
    assert.equal(video()!.currentTime, 42)
  } finally {
    Date.now = realNow
  }
})

test('桌機音訊列：同一個 ↗ 鈕開新分頁放 <audio controls>、無第二鈕、點檔名仍下載', async () => {
  phone = false
  served.a = [{ name: 'voice-note.wav', size: 16044, modified: 1, remaining_secs: 1800 }]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots, notices: [] } as never)
  await mount(<OutboxFiles />)
  await until(() => document.querySelector('.outbox-item') !== null, '音訊列出現')
  const previewBtn = document.querySelector<HTMLButtonElement>('.outbox-preview-btn')!
  assert.ok(previewBtn, '有 ↗ 播放鈕')
  assert.equal(previewBtn.getAttribute('aria-label'), '開新分頁播放 voice-note.wav')
  assert.equal(previewBtn.title, '開新分頁播放（不下載）')
  assert.equal(document.querySelector('.outbox-window-btn'), null, '不另加第二顆按鈕')
  popup = { doc: null, closed: 0 }
  await click(previewBtn)
  await until(() => popup?.doc?.querySelector('audio') !== null, '新分頁出現 audio')
  const audio = popup.doc!.querySelector('audio')!
  assert.equal(popup.doc!.title, 'voice-note.wav')
  assert.ok(popup.doc!.body.textContent?.includes('voice-note.wav'))
  assert.equal(audio.controls, true)
  assert.equal(audio.autoplay, true)
  assert.ok(audio.src.endsWith('/api/outbox-ticket/tok/voice-note.wav'))
  assert.deepEqual(tickets, [{ name: 'voice-note.wav', inline: true }])
  assert.equal(document.querySelector('.video-viewer'), null)
  let downloaded = ''
  HTMLAnchorElement.prototype.click = function clickDownload(this: HTMLAnchorElement) {
    downloaded = this.download
  }
  await click(document.querySelector<HTMLButtonElement>('.outbox-file')!)
  await until(() => downloaded === 'voice-note.wav', '點檔名仍下載')
})

test('手機音訊列：點整列直接開新分頁播放，不開站內播放器；被擋時提示', async () => {
  served.a = [{ name: 'clip.MP3', size: 4096, modified: 1, remaining_secs: 1800 }]
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots, notices: [] } as never)
  await mount(<PhoneOutboxTray />)
  await until(() => document.querySelector('.phone-outbox-bar') !== null, '收合列出現')
  await click(document.querySelector('.phone-outbox-bar')!)
  await until(() => document.querySelector('.phone-outbox-list .outbox-file') !== null, '音訊列出現')
  assert.equal(document.querySelector('.outbox-window-btn'), null, '音訊列不顯示影片的新視窗鈕')
  popup = { doc: null, closed: 0 }
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-list .outbox-file')!)
  await until(() => popup?.doc?.querySelector('audio') !== null, '新分頁出現 audio')
  const audio = popup.doc!.querySelector('audio')!
  assert.equal(popup.doc!.title, 'clip.MP3')
  assert.equal(audio.controls, true)
  assert.ok(audio.src.endsWith('/api/outbox-ticket/tok/clip.MP3'))
  assert.equal(document.querySelector('.video-viewer'), null)
  popup = null
  await click(document.querySelector<HTMLButtonElement>('.phone-outbox-list .outbox-file')!)
  await until(() => useStore.getState().notices.some((x) => x.text === '瀏覽器擋了彈出視窗'), '彈出視窗被擋的提示')
})
