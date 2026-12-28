import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { act, click, keydown, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { clearOutboxPreviews } from '../lib/outboxPreviewCache'
import { resetStoreForTest, useStore } from '../store/store'
import { resetVoiceCallForTest, useVoiceCallStore } from '../store/voiceCall'

let VoiceCallOverlay: typeof import('./VoiceCallOverlay').VoiceCallOverlay
const realFetch = globalThis.fetch
const realCreate = URL.createObjectURL
const realRevoke = URL.revokeObjectURL
let fetchedUrls: { method: string; url: string }[] = []
let served: Record<string, Array<{ name: string; size: number; modified: number; remaining_secs: number }>> = {}
let failImageFetch = false

async function waitFor<T>(fn: () => T | null | undefined, label: string): Promise<T> {
  for (let i = 0; i < 40; i++) {
    const val = fn()
    if (val) return val
    await settle()
  }
  const val = fn()
  assert.ok(val, label)
  return val
}

before(async () => {
  await setupDom()
  VoiceCallOverlay = (await import('./VoiceCallOverlay')).VoiceCallOverlay
})

after(async () => {
  globalThis.fetch = realFetch
  URL.createObjectURL = realCreate
  URL.revokeObjectURL = realRevoke
  clearOutboxPreviews()
  resetVoiceCallForTest()
  resetStoreForTest()
  await teardownDom()
})

beforeEach(() => {
  fetchedUrls = []
  served = {}
  failImageFetch = false
  globalThis.fetch = ((input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = (init?.method ?? 'GET').toUpperCase()
    fetchedUrls.push({ method, url })
    if (url.includes('/outbox/file?')) {
      if (failImageFetch) return Promise.resolve(new Response('{}', { status: 404 }))
      return Promise.resolve(new Response(new Blob(['png'], { type: 'image/png' }), { status: 200 }))
    }
    const listMatch = /\/bots\/([^/]+)\/outbox$/.exec(url)
    if (method === 'GET' && listMatch) {
      const botId = decodeURIComponent(listMatch[1])
      return Promise.resolve(
        new Response(JSON.stringify({ dir: `/tmp/outbox/${botId}`, reason: null, ttl_secs: 3600, files: served[botId] ?? [] }), {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        }),
      )
    }
    return Promise.resolve(new Response('{}', { status: 200, headers: { 'Content-Type': 'application/json' } }))
  }) as typeof fetch
  let seq = 0
  URL.createObjectURL = (() => `blob:test-img-${++seq}`) as typeof URL.createObjectURL
  URL.revokeObjectURL = (() => {}) as typeof URL.revokeObjectURL
  clearOutboxPreviews()
  resetVoiceCallForTest()
  resetStoreForTest()
})

afterEach(async () => {
  await unmountAll()
  await settle()
  globalThis.fetch = realFetch
  URL.createObjectURL = realCreate
  URL.revokeObjectURL = realRevoke
  clearOutboxPreviews()
  resetVoiceCallForTest()
  resetStoreForTest()
})

function seedBots() {
  useStore.setState({
    bots: [
      { id: 'b1', name: 'CallBot', project_id: 'p1', kind: 'claude', voiceCall: { ready: true, reason: null } } as never,
      { id: 'b2', name: 'OtherBot', project_id: 'p1', kind: 'claude', voiceCall: { ready: true, reason: null } } as never,
    ],
    selectedBotId: 'b1',
  } as never)
}

test('call page shows only new images after call start, ignores old and non-image files, newest wins, viewer opens on top and Escape closes viewer first', async () => {
  seedBots()
  const startedAt = 1_750_000_000_000
  const startSec = Math.floor(startedAt / 1000)
  served.b1 = [
    { name: 'old-shot.png', size: 1200, modified: startSec - 60, remaining_secs: 3500 },
    { name: 'voice-note.wav', size: 8000, modified: startSec + 10, remaining_secs: 3590 },
    { name: 'report.pdf', size: 4000, modified: startSec + 12, remaining_secs: 3592 },
    { name: 'first-shot.png', size: 1500, modified: startSec + 5, remaining_secs: 3585 },
    { name: 'latest-shot.png', size: 1800, modified: startSec + 20, remaining_secs: 3595 },
  ]

  await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({
      botId: 'b1',
      botName: 'CallBot',
      callId: 'c1',
      phase: 'listening',
      startedAt,
      sheetOpen: true,
    })
  })

  const card = await waitFor(() => document.querySelector('[data-k="vc-img-card"]'), 'image card appears during a live call')
  assert.equal(card.querySelector('.vc-img-name')?.textContent, 'latest-shot.png', 'newest image wins')
  assert.equal(card.querySelector('[data-k="vc-img-more"]')?.textContent, '另有 1 張', 'counts only new images (excludes old and non-image)')

  await click(card.querySelector<HTMLButtonElement>('[data-k="vc-img-more"]')!)
  const viewer = await waitFor(() => document.querySelector('.image-viewer'), 'clicking more opens ImageViewer')
  const modals = [...document.querySelectorAll('[role="dialog"]')]
  assert.equal(modals[modals.length - 1], viewer, 'ImageViewer is the top modal above the call page')
  assert.ok(viewer.textContent?.includes('2 / 2'), 'viewer opens on the second image in the 2-image list')
  assert.ok(viewer.textContent?.includes('first-shot.png'))

  await keydown(viewer, 'Escape')
  await settle()
  assert.equal(document.querySelector('.image-viewer'), null, 'Escape closes viewer first')
  assert.ok(document.querySelector('.vc-sheet'), 'call page remains open after closing viewer')

  await act(async () => {
    useVoiceCallStore.setState({ phase: 'ended', endedReason: 'hangup' })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="vc-img-card"]'), null, 'card disappears when call ends')
})

test('minimised card shows for call bot only, × closes card without deleting file, closed stays closed until a newer image arrives', async () => {
  seedBots()
  const startedAt = 1_750_000_100_000
  const startSec = Math.floor(startedAt / 1000)
  served.b1 = [
    { name: 'shot-1.png', size: 1400, modified: startSec + 5, remaining_secs: 3590 },
  ]
  served.b2 = [
    { name: 'other-bot-shot.png', size: 1400, modified: startSec + 8, remaining_secs: 3595 },
  ]

  await mount(<VoiceCallOverlay />)
  await act(async () => {
    useStore.setState({ selectedBotId: 'b2' } as never)
    useVoiceCallStore.setState({
      botId: 'b1',
      botName: 'CallBot',
      callId: 'c2',
      phase: 'listening',
      startedAt,
      sheetOpen: false,
    })
  })

  const mini = await waitFor(() => document.querySelector('[data-k="vc-img-mini"]'), 'minimised card appears when call is minimised')
  assert.equal(mini.querySelector('.vc-img-name')?.textContent, 'shot-1.png', 'shows call bot image even while viewing another bot chat')
  assert.equal(fetchedUrls.some((r) => r.url.includes('/bots/b2/outbox')), false, 'never fetches other bot outbox')

  await click(mini.querySelector<HTMLButtonElement>('[data-k="vc-img-mini-close"]')!)
  await settle()
  assert.equal(document.querySelector('[data-k="vc-img-mini"]'), null, '× closes minimised card')
  assert.equal(fetchedUrls.some((r) => r.method === 'DELETE'), false, 'closing card does not delete outbox file')

  await act(async () => {
    document.dispatchEvent(new Event('visibilitychange'))
  })
  await settle()
  assert.equal(document.querySelector('[data-k="vc-img-mini"]'), null, 'closed image does not come back on refresh')

  served.b1.push({ name: 'shot-2.png', size: 1600, modified: startSec + 15, remaining_secs: 3599 })
  await act(async () => {
    document.dispatchEvent(new Event('visibilitychange'))
  })
  const mini2 = await waitFor(() => document.querySelector('[data-k="vc-img-mini"]'), 'newer image brings minimised card back')
  assert.equal(mini2.querySelector('.vc-img-name')?.textContent, 'shot-2.png')

  await click(mini2.querySelector<HTMLButtonElement>('[data-k="vc-img-mini-open"]')!)
  const viewer = await waitFor(() => document.querySelector('.image-viewer'), 'tapping minimised card opens viewer')
  await keydown(viewer, 'Escape')
  await settle()
  assert.equal(document.querySelector('.image-viewer'), null)
  assert.equal(document.querySelector('[data-k="vc-img-mini"]'), null, 'seen image does not come back after closing viewer')
})

test('audio and non-image files alone produce no card on call page or minimised', async () => {
  seedBots()
  const startedAt = 1_750_000_200_000
  const startSec = Math.floor(startedAt / 1000)
  served.b1 = [
    { name: 'clip.wav', size: 2048, modified: startSec + 3, remaining_secs: 3590 },
    { name: 'demo.mp4', size: 4096, modified: startSec + 4, remaining_secs: 3591 },
    { name: 'notes.md', size: 512, modified: startSec + 5, remaining_secs: 3592 },
  ]

  await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({
      botId: 'b1',
      botName: 'CallBot',
      callId: 'c3',
      phase: 'speaking',
      startedAt,
      sheetOpen: true,
    })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="vc-img-card"]'), null)

  await act(async () => {
    useVoiceCallStore.setState({ sheetOpen: false })
  })
  await settle()
  assert.equal(document.querySelector('[data-k="vc-img-mini"]'), null)
})

test('failed openGallery keeps mini card with unavailable note without marking seen; CSS hides mini card on kb-open and keeps close button >= 40px', async () => {
  seedBots()
  const startedAt = 1_750_000_300_000
  const startSec = Math.floor(startedAt / 1000)
  failImageFetch = true
  served.b1 = [
    { name: 'broken-shot.png', size: 1400, modified: startSec + 5, remaining_secs: 3590 },
  ]

  await mount(<VoiceCallOverlay />)
  await act(async () => {
    useVoiceCallStore.setState({
      botId: 'b1',
      botName: 'CallBot',
      callId: 'c4',
      phase: 'listening',
      startedAt,
      sheetOpen: false,
    })
  })

  const mini = await waitFor(() => document.querySelector('[data-k="vc-img-mini"]'), 'mini card appears even when image fetch fails')
  await click(mini.querySelector<HTMLButtonElement>('[data-k="vc-img-mini-open"]')!)
  await settle()

  assert.equal(document.querySelector('.image-viewer'), null, 'viewer does not open when image load fails')
  const stillMini = document.querySelector('[data-k="vc-img-mini"]')
  assert.ok(stillMini, 'mini card stays visible when openGallery fails')
  assert.ok(stillMini.textContent?.includes('預覽載不出來'), 'card shows unavailable preview note')

  const css = readFileSync(resolve(import.meta.dirname, './callOutboxImages.css'), 'utf8')
  assert.match(css, /:root\[data-kb-open='1'\]\s*\.vc-img-mini\s*\{\s*display:\s*none;\s*\}/, 'CSS hides .vc-img-mini while keyboard is open')
  assert.match(css, /\.vc-img-mini-close\s*\{[^}]*min-width:\s*40px;[^}]*min-height:\s*40px;/, '.vc-img-mini-close is at least 40x40')
})
