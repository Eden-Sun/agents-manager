import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { ImageShelf } from './ImageShelf'
import { useShelf } from '../store/shelf'
import { resetStoreForTest } from '../store/store'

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

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
  globalThis.fetch = (() =>
    Promise.resolve(
      new Response(JSON.stringify({ dir: '/tmp/outbox-a', reason: null, ttl_secs: 3600, kept: false, files: [] }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      }),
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

test('phone width: shelf gets has-items with items and opens on am:shelf-open', async () => {
  installMatchMedia(390)
  localStorage.setItem('am.shelf.open', '0')
  await mount(<ImageShelf />)

  let aside = document.querySelector('.shelf')
  assert.ok(aside)
  assert.equal(aside.classList.contains('has-items'), false)
  assert.equal(aside.classList.contains('open'), false)

  await act(async () => {
    useShelf.getState().add([new File([new Uint8Array([1])], 'shot.jpg', { type: 'image/jpeg' })])
  })
  aside = document.querySelector('.shelf')
  assert.ok(aside)
  assert.equal(aside.classList.contains('has-items'), true, 'has-items appears so <=640px CSS keeps shelf visible')

  await act(async () => {
    window.dispatchEvent(new Event('am:shelf-open'))
  })
  aside = document.querySelector('.shelf')
  assert.ok(aside)
  assert.equal(aside.classList.contains('open'), true)
  assert.ok(document.querySelector('.shelf-body'), 'shelf body visible after am:shelf-open')
})
