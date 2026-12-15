import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { MobileScreenshot } from './MobileScreenshot'
import type { CropRect, RectBox } from '../lib/mobileScreenshot'
import { useShelf } from '../store/shelf'

let origMatchMedia: typeof window.matchMedia | undefined

before(async () => {
  await setupDom()
  origMatchMedia = window.matchMedia
})

afterEach(async () => {
  await unmountAll()
  useShelf.getState().clear()
  if (origMatchMedia) window.matchMedia = origMatchMedia
})

after(teardownDom)

function mockMedia(matches: boolean) {
  window.matchMedia = ((query: string) => ({
    matches,
    media: query,
    onchange: null,
    addEventListener: () => {},
    removeEventListener: () => {},
    addListener: () => {},
    removeListener: () => {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia
}

const ptr = (type: string, x: number, y: number, pointerId = 1) =>
  new PointerEvent(type, {
    bubbles: true,
    clientX: x,
    clientY: y,
    pointerId,
    isPrimary: true,
    pointerType: 'touch',
  })

function fakeCanvas(): HTMLCanvasElement {
  const c = document.createElement('canvas')
  c.width = 390
  c.height = 844
  c.toDataURL = () => 'data:image/png;base64,iVBORw0KGgo='
  return c
}

test('desktop viewport ignores 2 rapid taps', async () => {
  mockMedia(false)
  let captured = 0
  await mount(
    <MobileScreenshot
      capture={async () => {
        captured += 1
        return fakeCanvas()
      }}
    />,
  )

  await act(async () => {
    for (let i = 0; i < 2; i++) {
      document.body.dispatchEvent(ptr('pointerdown', 100, 100))
      document.body.dispatchEvent(ptr('pointerup', 100, 100))
    }
  })

  assert.equal(captured, 0)
  assert.equal(document.querySelector('.mshot-overlay'), null)
})

test('mobile double-tap on a button does not capture', async () => {
  mockMedia(true)
  let captured = 0
  await mount(
    <MobileScreenshot
      capture={async () => {
        captured += 1
        return fakeCanvas()
      }}
    />,
  )
  const btn = document.createElement('button')
  btn.textContent = 'tap me'
  document.body.appendChild(btn)

  await act(async () => {
    for (let i = 0; i < 2; i++) {
      btn.dispatchEvent(ptr('pointerdown', 120, 220))
      btn.dispatchEvent(ptr('pointerup', 120, 220))
    }
  })

  assert.equal(captured, 0)
  assert.equal(document.querySelector('.mshot-overlay'), null)
})

test('mobile 2 rapid taps captures, draws boxes, undoes, and saves to shelf', async () => {
  mockMedia(true)
  let renderedBoxes: readonly RectBox[] = []
  let renderedCrop: CropRect | null = null

  await mount(
    <MobileScreenshot
      capture={async () => fakeCanvas()}
      render={async (_src, boxes, crop) => {
        renderedBoxes = boxes
        renderedCrop = crop
        return new File([new Uint8Array([137, 80, 78, 71])], 'screenshot-test.jpg', {
          type: 'image/jpeg',
        })
      }}
    />,
  )

  await act(async () => {
    document.body.dispatchEvent(ptr('pointerdown', 120, 220))
    document.body.dispatchEvent(ptr('pointerup', 120, 220))
  })
  assert.equal(document.querySelector('.mshot-overlay'), null, 'single tap must not open overlay')

  await act(async () => {
    document.body.dispatchEvent(ptr('pointerdown', 120, 220))
    document.body.dispatchEvent(ptr('pointerup', 120, 220))
  })

  const overlay = document.querySelector('.mshot-overlay')
  assert.ok(overlay, 'overlay must open after 2 rapid taps')

  const stage = document.querySelector<HTMLDivElement>('.mshot-stage')!
  stage.getBoundingClientRect = () =>
    ({ left: 0, top: 0, width: 200, height: 400, right: 200, bottom: 400, x: 0, y: 0, toJSON: () => ({}) })

  await act(async () => {
    stage.dispatchEvent(ptr('pointerdown', 20, 40, 2))
    stage.dispatchEvent(ptr('pointermove', 120, 200, 2))
    stage.dispatchEvent(ptr('pointerup', 120, 200, 2))
  })
  assert.equal(document.querySelectorAll('.mshot-rect').length, 1)

  await act(async () => {
    stage.dispatchEvent(ptr('pointerdown', 10, 10, 3))
    stage.dispatchEvent(ptr('pointermove', 80, 80, 3))
    stage.dispatchEvent(ptr('pointerup', 80, 80, 3))
  })
  assert.equal(document.querySelectorAll('.mshot-rect').length, 2)

  const buttons = Array.from(document.querySelectorAll<HTMLButtonElement>('.mshot-btn'))
  const undoBtn = buttons.find((b) => b.textContent === '復原')!
  const saveBtn = buttons.find((b) => b.textContent === '放進暫存區')!

  await act(async () => {
    undoBtn.click()
  })
  assert.equal(document.querySelectorAll('.mshot-rect').length, 1)

  const cropModeBtn = Array.from(document.querySelectorAll<HTMLButtonElement>('.mshot-btn')).find((b) => b.textContent === '裁切')!
  assert.ok(cropModeBtn, 'crop mode toggle exists')
  await act(async () => {
    cropModeBtn.click()
  })
  assert.ok(document.querySelector('[data-crop-handle="nw"]'), 'crop handles render in crop mode')

  await act(async () => {
    stage.dispatchEvent(ptr('pointerdown', 0, 0, 4))
    stage.dispatchEvent(ptr('pointermove', 40, 80, 4))
    stage.dispatchEvent(ptr('pointerup', 40, 80, 4))
  })
  const frame = document.querySelector<HTMLDivElement>('.mshot-crop-frame')
  assert.ok(frame, 'crop frame renders after drag')
  assert.ok(Math.abs(parseFloat(frame.style.left) - 20) < 0.01)
  assert.ok(Math.abs(parseFloat(frame.style.width) - 80) < 0.01)
  assert.ok(document.querySelectorAll('.mshot-scrim').length >= 4, 'scrims render outside crop')

  await act(async () => {
    saveBtn.click()
  })

  assert.equal(document.querySelector('.mshot-overlay'), null, 'overlay closes after saving')
  assert.equal(renderedBoxes.length, 1)
  const rc = renderedCrop as CropRect | null
  assert.ok(rc)
  assert.equal(Math.round(rc.x * 100), 20)
  assert.equal(Math.round(rc.w * 100), 80)
  assert.equal(useShelf.getState().items.length, 1)
  assert.equal(useShelf.getState().items[0].name, 'screenshot-test.jpg')
})
