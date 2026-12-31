import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { useViewportPin } from './useViewportPin'

let realMatchMedia: typeof window.matchMedia
before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
})
afterEach(async () => {
  await unmountAll()
  delete (window as { visualViewport?: unknown }).visualViewport
  window.matchMedia = realMatchMedia
})
after(async () => {
  await teardownDom()
})


function narrowMatchMedia() {
  window.matchMedia = ((query: string) => ({
    get matches() { return query === '(max-width: 1366px)' },
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia
}

function fakeViewport(height: number, offsetTop: number) {
  const vv = Object.assign(new EventTarget(), { width: 390, height, offsetTop, pageTop: offsetTop, pageLeft: 0, offsetLeft: 0, scale: 1 })
  Object.defineProperty(window, 'visualViewport', { configurable: true, value: vv })
  return vv
}

function Probe({ onReady }: { onReady: (set: (height: number) => void) => void }) {
  onReady(useViewportPin())
  return null
}

const root = () => document.documentElement

test('--vvt follows visualViewport.offsetTop, updates on viewport scroll, and is removed on unmount', async () => {
  narrowMatchMedia()
  const vv = fakeViewport(508, 60)
  await mount(<Probe onReady={() => {}} />)
  assert.equal(root().style.getPropertyValue('--vvh'), '508px')
  assert.equal(root().style.getPropertyValue('--vvt'), '60px')

  vv.offsetTop = 24
  vv.dispatchEvent(new Event('scroll'))
  assert.equal(root().style.getPropertyValue('--vvt'), '24px')

  vv.height = 600
  vv.dispatchEvent(new Event('resize'))
  assert.equal(root().style.getPropertyValue('--vvh'), '600px')

  await unmountAll()
  assert.equal(root().style.getPropertyValue('--vvt'), '')
  assert.equal(root().style.getPropertyValue('--vvh'), '')
})

test('--vvt is 0 while the app keyboard height is used, and back to the viewport offset after it closes', async () => {
  narrowMatchMedia()
  fakeViewport(844, 60)
  let setHeight: (height: number) => void = () => {}
  await mount(<Probe onReady={(set) => { setHeight = set }} />)
  assert.equal(root().style.getPropertyValue('--vvt'), '60px')

  setHeight(336)
  assert.equal(root().style.getPropertyValue('--vvt'), '0px')
  assert.equal(root().style.getPropertyValue('--vvh'), `${window.innerHeight - 336}px`)

  setHeight(0)
  assert.equal(root().style.getPropertyValue('--vvt'), '60px')
})
