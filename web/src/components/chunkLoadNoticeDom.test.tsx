import test, { after, afterEach, before, beforeEach } from 'node:test'
import assert from 'node:assert/strict'
import { lazy, Suspense } from 'react'
import { act, click, mount, settle, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { ChunkBoundary } from '../lib/ChunkBoundary'
import { clearMarkdownCache, markdownCacheStats } from '../lib/markdownCache'
import { markdownComponents } from '../lib/markdownComponents'
import { announceStaleBundle, dismissStaleBundle, resetStaleBundleForTest } from '../lib/staleBundle'
import { ChunkLoadNotice } from './ChunkLoadNotice'
import { MarkdownBoundary, SafeMarkdown } from './SafeMarkdown'

const CHUNK = 'Failed to fetch dynamically imported module: http://h/assets/x-OLD.js'
const realError = console.error
before(setupDom)
beforeEach(() => {
  clearMarkdownCache()
  resetStaleBundleForTest()
  console.error = () => {}
})
afterEach(async () => {
  await unmountAll()
  console.error = realError
  resetStaleBundleForTest()
})
after(teardownDom)

async function renderFailing(message: string) {
  const components = markdownComponents('b1')
  const link = components.a
  components.a = (() => { throw new TypeError(message) }) as typeof link
  try {
    const root = await mount(<SafeMarkdown text="[原文](https://example.com)" botId="b1" />)
    await settle(20)
    return root
  } finally {
    components.a = link
  }
}

test('chunk 失敗：原文加重新整理提示，不淘汰 Markdown 快取', async () => {
  const root = await renderFailing(CHUNK)
  assert.match(root.querySelector('pre.md-plain')?.textContent ?? '', /原文/)
  assert.match(root.textContent ?? '', /介面已更新或元件載入失敗/)
  assert.doesNotMatch(root.textContent ?? '', /格式太複雜/)
  assert.equal(markdownCacheStats().size, 1)
})

test('渲染錯誤：維持原本文案並淘汰快取', async () => {
  const root = await renderFailing('renderer failed')
  assert.match(root.textContent ?? '', /格式太複雜/)
  assert.doesNotMatch(root.textContent ?? '', /元件載入失敗/)
  assert.equal(markdownCacheStats().size, 0)
})

test('換版橫幅出現時原位置不重複說；收起橫幅後提示回來', async () => {
  const root = await mount(<><div id="a"><ChunkLoadNotice inline /></div><div id="b"><ChunkLoadNotice /></div></>)
  assert.equal(root.querySelectorAll('button').length, 2)
  await act(() => announceStaleBundle('/assets/main-B.js'))
  assert.equal(root.querySelector('#a')!.textContent, '')
  assert.equal(root.querySelector('#b')!.textContent, '這個區塊沒有載入')
  await act(() => dismissStaleBundle('/assets/main-B.js'))
  assert.equal(root.querySelectorAll('button').length, 2)
})

test('一個 lazy 區塊失敗只換掉那一塊，浮動提示可以關閉', async () => {
  const Broken = lazy(async () => { throw new TypeError(CHUNK) })
  let closed = 0
  const root = await mount(
    <>
      <p>其他畫面</p>
      <ChunkBoundary fallback={<ChunkLoadNotice onClose={() => void closed++} />}>
        <Suspense fallback={null}><Broken /></Suspense>
      </ChunkBoundary>
    </>,
  )
  assert.equal(root.textContent, '其他畫面')
  const notice = document.querySelector('.chunk-load-notice.floating')!
  await click([...notice.querySelectorAll('button')].find((b) => b.textContent === '關閉')!)
  assert.equal(closed, 1)
})

test('一般錯誤穿過 ChunkBoundary 交給外層', async () => {
  function Boom(): never { throw new Error('boom') }
  const root = await mount(
    <MarkdownBoundary plain={<p>外層</p>}>
      <ChunkBoundary fallback={<p>chunk</p>}><Boom /></ChunkBoundary>
    </MarkdownBoundary>,
  )
  assert.equal(root.textContent, '外層')
})
