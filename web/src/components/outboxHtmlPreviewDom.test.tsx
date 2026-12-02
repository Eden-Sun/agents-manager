import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, settle, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { resetStoreForTest, useStore } from '../store/store'
import { OutboxFiles } from './OutboxFiles'

const realFetch = globalThis.fetch
const realCreate = URL.createObjectURL
const realRevoke = URL.revokeObjectURL
let realOpen: typeof window.open
const json = (body: unknown) => new Response(JSON.stringify(body), { status: 200, headers: { 'content-type': 'application/json' } })
const HTML = '<h1>hi</h1><script src="https://cdn.jsdelivr.net/npm/chart.js"></script>'
const fetched: string[] = []
const revoked: string[] = []
const created: Blob[] = []
const realSetInterval = globalThis.setInterval
const realClearInterval = globalThis.clearInterval
const polls: Array<() => void> = []
let opened: { opener: unknown; href: string; closed: boolean; document: Document } | null = null

before(async () => {
  await setupDom()
  realOpen = window.open
  window.open = (() => {
    const state = { opener: window as unknown, href: '', closed: false, document: document.implementation.createHTMLDocument() }
    opened = state
    return {
      document: state.document,
      get closed() { return state.closed },
      close() { state.closed = true },
      get opener() { return state.opener },
      set opener(v: unknown) { state.opener = v },
      location: { get href() { return state.href }, set href(v: string) { state.href = v } },
    } as unknown as Window
  }) as typeof window.open
  globalThis.fetch = ((input: string) => {
    const url = String(input)
    fetched.push(url)
    if (url.startsWith('blob:')) return Promise.resolve(new Response(HTML, { status: 200, headers: { 'content-type': 'application/octet-stream' } }))
    if (url.includes('/outbox/file')) return Promise.resolve(new Response(HTML, { status: 200, headers: { 'content-type': 'application/octet-stream' } }))
    return Promise.resolve(json({
      dir: '/x', reason: null, ttl_secs: 3600, kept: false,
      files: ['chart.html', 'old.htm', 'note.txt', 'logo.svg', 'data.xyz'].map((name) => ({ name, size: 3, modified: 1, remaining_secs: 1800 })),
    }))
  }) as typeof fetch
  globalThis.setInterval = (((h: () => void) => { polls.push(h); return polls.length }) as unknown) as typeof setInterval
  globalThis.clearInterval = (() => {}) as typeof clearInterval
  let n = 0
  URL.createObjectURL = ((b: Blob) => { created.push(b); return `blob:test-${++n}` }) as typeof URL.createObjectURL
  URL.revokeObjectURL = ((u: string) => { revoked.push(u) }) as typeof URL.revokeObjectURL
})

afterEach(async () => {
  await unmountAll()
  fetched.length = 0
  revoked.length = 0
  created.length = 0
  polls.length = 0
  opened = null
})

after(async () => {
  globalThis.fetch = realFetch
  window.open = realOpen
  globalThis.setInterval = realSetInterval
  globalThis.clearInterval = realClearInterval
  URL.createObjectURL = realCreate
  URL.revokeObjectURL = realRevoke
  resetStoreForTest()
  await teardownDom()
})

const bots = [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }]
const previewBtn = (name: string) => document.querySelector<HTMLButtonElement>(`button.outbox-preview-btn[aria-label*="${name}"]`)

test('.html／.htm 與 .txt 有 ↗，.svg 與未列副檔名沒有；title 相同（不再標沙盒）', async () => {
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots, previews: {} } as never)
  await mount(<OutboxFiles />)
  await until(() => document.querySelectorAll('button.outbox-file').length === 5, '清單載入')
  assert.ok(previewBtn('chart.html'))
  assert.ok(previewBtn('old.htm'))
  assert.ok(previewBtn('note.txt'))
  assert.equal(previewBtn('logo.svg'), null)
  assert.equal(previewBtn('data.xyz'), null)
  assert.equal(previewBtn('chart.html')!.title, '開新分頁預覽（不下載）')
})

test('HTML 預覽用 opaque origin sandbox 保留報表的外部腳本', async () => {
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots, previews: {} } as never)
  await mount(<OutboxFiles />)
  await until(() => document.querySelectorAll('button.outbox-file').length === 5, '清單載入')
  await click(previewBtn('chart.html')!)
  await until(() => Boolean(opened?.document.querySelector('iframe')), '預覽 iframe')
  const frame = opened!.document.querySelector('iframe')!
  assert.equal(opened!.opener, null)
  assert.equal(opened!.href, '')
  assert.equal(frame.getAttribute('sandbox'), 'allow-scripts')
  assert.equal(frame.srcdoc, HTML)
  assert.ok(!created.some((blob) => blob.type.startsWith('text/html')))
  assert.ok(fetched.some((url) => url.includes('chart.html') && !url.includes('inline=1')))
  assert.ok(revoked.length >= 1)
})

test('其他副檔名（.txt）行為不變：走 inline 下載，不重包成 text/html', async () => {
  useStore.setState({ selectedProjectId: null, selectedBotId: 'a', bots, previews: {} } as never)
  await mount(<OutboxFiles />)
  await until(() => document.querySelectorAll('button.outbox-file').length === 5, '清單載入')
  await click(previewBtn('note.txt')!)
  await until(() => opened !== null && opened.href !== '', '新分頁導向')
  await settle()
  assert.ok(fetched.some((u) => u.includes('/outbox/file') && u.includes('inline=1')), 'txt 走 inline=1')
  assert.ok(!created.some((b) => b.type.startsWith('text/html')), '沒有 text/html 的 blob')
})
