import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { act, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { ImageShelf } from './ImageShelf'
import { useShelf } from '../store/shelf'
import { resetStoreForTest, useStore } from '../store/store'

let realMatchMedia: typeof window.matchMedia
const realFetch = globalThis.fetch

function installMatchMedia(width: number) {
  window.matchMedia = ((query: string) => {
    const maxM = query.match(/max-width:\s*(\d+)px/)
    const minM = query.match(/min-width:\s*(\d+)px/)
    const matches = (maxM ? width <= Number(maxM[1]) : true) && (minM ? width >= Number(minM[1]) : true)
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

function ShelfWithComposer() {
  return (
    <>
      <div className="composer">
        <textarea aria-label="composer" />
      </div>
      <ImageShelf />
    </>
  )
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
  globalThis.fetch = (() =>
    Promise.resolve(
      new Response(
        JSON.stringify({
          dir: '/tmp/outbox-a',
          reason: null,
          ttl_secs: 3600,
          kept: false,
          files: [{ name: 'result.txt', size: 12, modified: 9, remaining_secs: 3500 }],
        }),
        {
          status: 200,
          headers: { 'content-type': 'application/json' },
        },
      ),
    )) as typeof fetch
})

afterEach(async () => {
  await unmountAll()
  localStorage.clear()
  useShelf.getState().clear()
  resetStoreForTest()
})

after(async () => {
  window.matchMedia = realMatchMedia
  globalThis.fetch = realFetch
  await teardownDom()
})

test('phone width: open shelf omits OutboxFiles, caps height, and collapses to handle bar on composer focus', async () => {
  installMatchMedia(390)
  useStore.setState({
    selectedBotId: 'a',
    bots: [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }],
  } as never)
  useShelf.getState().add([new File([new Uint8Array([1])], 'shot.jpg', { type: 'image/jpeg' })])
  await mount(<ShelfWithComposer />)

  assert.ok(document.querySelector('.shelf.open.has-items'))
  assert.ok(document.querySelector('.shelf-head'))
  assert.ok(document.querySelector('.shelf-list .shelf-card'))
  assert.equal(document.querySelector('.outbox-files'), null, 'phone shelf must not render OutboxFiles')

  const styles = readFileSync(new URL('../styles.css', import.meta.url), 'utf8')
  const shelfCss = readFileSync(new URL('./imageShelf.css', import.meta.url), 'utf8')
  assert.match(styles, /@media \(width <= 640px\) \{[\s\S]*\.shelf \{[^}]*max-height:\s*min\(calc\(176px \+ env\(safe-area-inset-bottom\)\), calc\(var\(--vvh, 100dvh\) \* 0\.35\)\)/)
  assert.match(shelfCss, /@media \(width <= 1024px\) \{[\s\S]*\.shelf-list \{[^}]*flex-direction:\s*row[^}]*overflow-y:\s*hidden/)

  const textarea = document.querySelector<HTMLTextAreaElement>('.composer textarea')!
  await act(async () => {
    textarea.focus()
  })

  await until(() => document.querySelector('.shelf.open') === null, 'shelf collapses when composer textarea is focused')
  assert.equal(document.querySelector('.shelf-body'), null)
  assert.ok(document.querySelector('.shelf.has-items'))
  assert.ok(document.querySelector('.shelf-handle'), 'collapsed shelf leaves handle bar reachable')
})

for (const width of [1280, 1920]) {
  test(`desktop width (${width}px): open shelf keeps OutboxFiles and stays open on composer focus`, async () => {
    installMatchMedia(width)
    useStore.setState({
      selectedBotId: 'a',
      bots: [{ id: 'a', name: 'alpha', parent_bot_id: null, managed_by: 'user', project_id: 'p1', kind: 'claude', identity: null }],
    } as never)
    useShelf.getState().add([new File([new Uint8Array([1])], 'shot.jpg', { type: 'image/jpeg' })])
    await mount(<ShelfWithComposer />)

    await until(() => document.querySelector('.outbox-files') !== null, 'desktop shelf keeps OutboxFiles')
    const textarea = document.querySelector<HTMLTextAreaElement>('.composer textarea')!
    await act(async () => {
      textarea.focus()
    })

    assert.ok(document.querySelector('.shelf.open'), 'desktop shelf remains open on composer focus')
    assert.ok(document.querySelector('.outbox-files'))
  })
}
