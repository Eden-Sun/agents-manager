import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, click, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { ImageShelf } from './ImageShelf'
import { MobilePreview } from './MobilePreview'
import { OutboxFiles } from './OutboxFiles'
import { useShelf } from '../store/shelf'
import { resetStoreForTest, useStore } from '../store/store'
import {
  resetMobilePreviewForTest,
  setMobilePreviewDevice,
  setMobilePreviewOpen,
} from '../store/mobilePreview'
import { DRAWER_QUERY, TABLET_QUERY } from '../hooks/useMediaQuery'

let realMatchMedia: typeof window.matchMedia
const realFetch = globalThis.fetch
let mockWidth = 1600
let outboxFiles: { name: string; size: number; modified: number; remaining_secs: number }[] = []

function installMatchMedia(width: number) {
  mockWidth = width
  window.matchMedia = ((query: string) => {
    const matches = (() => {
      if (query === DRAWER_QUERY) return mockWidth <= 1024
      if (query === TABLET_QUERY) return mockWidth >= 641 && mockWidth <= 1366
      const maxM = query.match(/max-width:\s*(\d+)px/)
      const minM = query.match(/min-width:\s*(\d+)px/)
      return (maxM ? mockWidth <= Number(maxM[1]) : true) && (minM ? mockWidth >= Number(minM[1]) : true)
    })()
    return {
      matches,
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent() {
        return false
      },
    } as MediaQueryList
  }) as typeof window.matchMedia
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
  installMatchMedia(1600)
  globalThis.fetch = (() =>
    Promise.resolve(
      new Response(JSON.stringify({ dir: '/tmp/outbox-a', reason: null, ttl_secs: 3600, kept: false, files: outboxFiles }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
    )) as typeof fetch
})

afterEach(async () => {
  await unmountAll()
  localStorage.clear()
  useShelf.getState().clear()
  outboxFiles = []
  resetStoreForTest()
  resetMobilePreviewForTest()
  installMatchMedia(1600)
})

after(async () => {
  window.matchMedia = realMatchMedia
  globalThis.fetch = realFetch
  await teardownDom()
})

const helpSnippet = '拖到這裡先放著'

test('no preview and no bot files keeps the help paragraph visible', async () => {
  localStorage.setItem('am.shelf.open', '1')
  await mount(<ImageShelf />)
  const empty = document.querySelector('.shelf-empty')
  assert.ok(empty?.textContent?.includes(helpSnippet))
  const add = document.querySelector<HTMLButtonElement>('.shelf-add')!
  assert.equal(add.hasAttribute('aria-describedby'), false)
  assert.equal(add.getAttribute('title'), null)
})

test('desktop preview open hides help paragraph and moves text to + button tooltip and aria description', async () => {
  localStorage.setItem('am.shelf.open', '1')
  setMobilePreviewOpen(true)
  await mount(<ImageShelf />)
  assert.equal(document.querySelector('.shelf-empty'), null)
  const add = document.querySelector<HTMLButtonElement>('.shelf-add')!
  assert.ok(add.title.includes(helpSnippet))
  const descId = add.getAttribute('aria-describedby')
  assert.ok(descId)
  assert.ok(document.getElementById(descId!)?.textContent?.includes(helpSnippet))
})

test('listed bot files hide help paragraph and move text to + button even without preview', async () => {
  localStorage.setItem('am.shelf.open', '1')
  outboxFiles = [{ name: 'report.png', size: 189_000, modified: 9, remaining_secs: 3500 }]
  useStore.setState({
    selectedBotId: 'a',
    bots: [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }],
  } as never)
  await mount(<ImageShelf />)
  await until(() => document.querySelector('.outbox-item') !== null, 'outbox loaded')
  assert.equal(document.querySelector('.shelf-empty'), null)
  const add = document.querySelector<HTMLButtonElement>('.shelf-add')!
  assert.ok(add.title.includes(helpSnippet))
  const descId = add.getAttribute('aria-describedby')
  assert.ok(descId)
  assert.ok(document.getElementById(descId!)?.textContent?.includes(helpSnippet))
})

test('dropping a file onto the shelf works and highlights even when help paragraph is hidden', async () => {
  localStorage.setItem('am.shelf.open', '1')
  setMobilePreviewOpen(true)
  await mount(<ImageShelf />)
  assert.equal(document.querySelector('.shelf-empty'), null)
  const body = document.querySelector<HTMLElement>('.shelf-body')!
  const file = new File(['hello'], 'drop.txt', { type: 'text/plain' })
  const makeDrag = (type: string) => {
    const ev = new Event(type, { bubbles: true, cancelable: true })
    Object.defineProperty(ev, 'dataTransfer', {
      value: { types: ['Files'], files: [file], dropEffect: 'none', getData: () => '' },
    })
    return ev
  }
  await act(async () => {
    body.dispatchEvent(makeDrag('dragenter'))
  })
  assert.ok(document.querySelector('.shelf.dropping'))
  assert.ok(document.querySelector('.shelf-veil'))
  await act(async () => {
    body.dispatchEvent(makeDrag('drop'))
  })
  assert.equal(document.querySelector('.shelf.dropping'), null)
  assert.equal(useShelf.getState().items.length, 1)
  assert.ok(document.querySelector('.shelf-card'))
})

test('MobilePreview merges header and devices into one row with all controls, labels, and active size tooltip', async () => {
  localStorage.setItem('am.mobilePreview.keyboard', '0')
  setMobilePreviewOpen(true)
  setMobilePreviewDevice('phone')
  await mount(<MobilePreview />)

  const head = document.querySelector<HTMLElement>('.mobile-preview > .mp-head')
  assert.ok(head, 'single .mp-head row exists')
  assert.equal(document.querySelector('.mobile-preview > .mp-devices'), null, 'no separate second device row')
  assert.equal(document.querySelector('.mp-size'), null, 'size text moved to tooltip')

  const devGroup = head!.querySelector('.mp-devices')
  assert.ok(devGroup, 'device group lives inside .mp-head')
  const devBtns = [...devGroup!.querySelectorAll<HTMLButtonElement>('.mp-dev-btn')]
  assert.deepEqual(
    devBtns.map((b) => b.getAttribute('aria-label')),
    ['手機', 'iPad 直', 'iPad 橫'],
  )
  assert.equal(devBtns[0].getAttribute('aria-pressed'), 'true')
  assert.match(devBtns[0].title, /393×852 · 50%/)
  assert.equal(devBtns[1].getAttribute('aria-pressed'), 'false')
  assert.doesNotMatch(devBtns[1].title, /×/)
  for (const b of devBtns) {
    assert.ok(b.querySelector('svg'), 'device button renders SVG icon')
  }

  const kb = head!.querySelector<HTMLButtonElement>('.mp-keyboard-toggle')!
  const frame = () => document.querySelector<HTMLIFrameElement>('.mp-frame')!
  assert.equal(kb.getAttribute('aria-label'), '顯示鍵盤')
  assert.equal(kb.title, '顯示鍵盤')
  assert.equal(kb.getAttribute('aria-pressed'), 'false')
  assert.ok(kb.querySelector('svg'))
  assert.equal(kb.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true })), false)
  await click(kb)
  assert.equal(frame().getAttribute('data-keyboard'), 'show')
  await act(async () => {
    frame().setAttribute('data-keyboard', 'on')
    await new Promise((r) => setTimeout(r, 10))
  })
  assert.equal(kb.getAttribute('aria-pressed'), 'true')
  assert.equal(kb.getAttribute('aria-label'), '收起鍵盤')
  assert.equal(kb.title, '收起鍵盤')
  await click(kb)
  assert.equal(frame().getAttribute('data-keyboard'), 'hide')
  await act(async () => {
    frame().setAttribute('data-keyboard', 'on')
    await new Promise((r) => setTimeout(r, 10))
  })
  assert.equal(kb.getAttribute('aria-pressed'), 'true')

  const reload = head!.querySelector<HTMLButtonElement>('button[aria-label="重新載入預覽"]')!
  assert.ok(reload)
  await click(reload)
  assert.equal(kb.getAttribute('aria-pressed'), 'false')
  assert.equal(frame().getAttribute('data-keyboard'), 'off')

  await act(async () => {
    frame().setAttribute('data-keyboard', 'on')
    await new Promise((r) => setTimeout(r, 10))
  })
  assert.equal(kb.getAttribute('aria-pressed'), 'true')
  await click(devBtns[1])
  assert.equal(kb.getAttribute('aria-pressed'), 'false')
  assert.equal(devBtns[1].getAttribute('aria-pressed'), 'true')
  assert.match(devBtns[1].title, /834×1194 · \d+%/)

  const close = head!.querySelector<HTMLButtonElement>('button[aria-label="關閉手機預覽"]')!
  assert.ok(close)
  await click(close)
  assert.equal(document.querySelector('.mobile-preview'), null)
})

test('OutboxFiles uses short remaining time with full text in tooltip on desktop with preview closed or open', async () => {
  outboxFiles = [{ name: 'shot.png', size: 189_000, modified: 9, remaining_secs: 3500 }]
  useStore.setState({
    selectedBotId: 'a',
    bots: [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }],
  } as never)

  setMobilePreviewOpen(false)
  await mount(<OutboxFiles />)
  await until(() => document.querySelector('.outbox-meta-ttl') !== null, 'closed-preview ttl rendered')
  const closedTtl = document.querySelector<HTMLElement>('.outbox-meta-ttl')!
  assert.equal(closedTtl.textContent, '59 分')
  assert.equal(closedTtl.title, '剩 59 分鐘')

  await unmountAll()
  setMobilePreviewOpen(true)
  setMobilePreviewDevice('phone')
  await mount(<OutboxFiles />)
  await until(() => document.querySelector('.outbox-meta-ttl') !== null, 'phone-preview ttl rendered')
  const narrowTtl = document.querySelector<HTMLElement>('.outbox-meta-ttl')!
  assert.equal(narrowTtl.textContent, '59 分')
  assert.equal(narrowTtl.title, '剩 59 分鐘')

  await unmountAll()
  setMobilePreviewDevice('ipad-portrait')
  await mount(<OutboxFiles />)
  await until(() => document.querySelector('.outbox-meta-ttl') !== null, 'ipad ttl rendered')
  const ipadTtl = document.querySelector<HTMLElement>('.outbox-meta-ttl')!
  assert.equal(ipadTtl.textContent, '59 分')
  assert.equal(ipadTtl.title, '剩 59 分鐘')
})

test('bottom shelf at <=1024px keeps help paragraph with bot files and scopes flex fill to >1024px', async () => {
  installMatchMedia(1024)
  localStorage.setItem('am.shelf.open', '1')
  setMobilePreviewOpen(true)
  outboxFiles = [
    { name: 'a.pdf', size: 12_000, modified: 9, remaining_secs: 3500 },
    { name: 'b.png', size: 24_000, modified: 8, remaining_secs: 3400 },
  ]
  useStore.setState({
    selectedBotId: 'a',
    bots: [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }],
  } as never)
  await mount(<ImageShelf />)
  await until(() => document.querySelectorAll('.outbox-item').length === 2, 'outbox loaded at 1024px')
  assert.ok(document.querySelector('.shelf-list'), 'shelf-list stays rendered on bottom shelf')
  assert.ok(document.querySelector('.shelf-empty')?.textContent?.includes(helpSnippet), 'help paragraph stays on bottom shelf')
  const add = document.querySelector<HTMLButtonElement>('.shelf-add')!
  assert.equal(add.hasAttribute('aria-describedby'), false)
  const css = readFileSync(new URL('./outboxFiles.css', import.meta.url), 'utf8')
  assert.match(css, /@media \(width > 1024px\)\s*\{[\s\S]*\.shelf-body:not\(:has\(\.shelf-list\)\) > \.outbox-files:not\(\.compact\)\s*\{\s*flex:\s*1 1 0;/)
})
