import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { useRef, useState } from 'react'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { MobileScreenshot } from './MobileScreenshot'
import { useDismiss } from '../lib/useDismiss'
import { useDialogFocus } from '../hooks/useDialogFocus'
import { useHoldToConfirm } from '../hooks/useHoldToConfirm'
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
  assert.ok(document.querySelector('.mshot-crop-frame'), 'frame is drawn at full crop in the default crop mode')
  const defaultCropBtn = Array.from(document.querySelectorAll<HTMLButtonElement>('.mshot-btn')).find((b) => b.textContent === '裁切')!
  assert.equal(defaultCropBtn.getAttribute('aria-pressed'), 'true', 'crop is the default mode')
  assert.equal(document.querySelectorAll('[data-crop-handle]').length, 8, 'all handles render at full crop')
  const boxModeBtn0 = Array.from(document.querySelectorAll<HTMLButtonElement>('.mshot-btn')).find((b) => b.textContent === '畫框')!
  await act(async () => {
    boxModeBtn0.click()
  })
  assert.equal(document.querySelector('.mshot-crop-frame'), null, 'box mode at full crop draws no frame')
  assert.equal(document.querySelectorAll('[data-crop-handle]').length, 0, 'box mode draws no handles')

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
  assert.ok(document.querySelector('.mshot-crop-frame'), 'box-mode crop frame remains visible in crop mode')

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

async function openEditor() {
  await mount(
    <MobileScreenshot
      capture={async () => fakeCanvas()}
      render={async (_src, _boxes, crop) => {
        ;(globalThis as unknown as { __shotCrop?: CropRect }).__shotCrop = crop
        return new File([new Uint8Array([137, 80, 78, 71])], 'screenshot-test.jpg', { type: 'image/jpeg' })
      }}
    />,
  )
  await act(async () => {
    document.body.dispatchEvent(ptr('pointerdown', 120, 220))
    document.body.dispatchEvent(ptr('pointerup', 120, 220))
    document.body.dispatchEvent(ptr('pointerdown', 120, 220))
    document.body.dispatchEvent(ptr('pointerup', 120, 220))
  })
  const stage = document.querySelector<HTMLDivElement>('.mshot-stage')!
  stage.getBoundingClientRect = () =>
    ({ left: 0, top: 0, width: 200, height: 400, right: 200, bottom: 400, x: 0, y: 0, toJSON: () => ({}) })
  return stage
}

const btnByText = (text: string) =>
  Array.from(document.querySelectorAll<HTMLButtonElement>('.mshot-btn')).find((b) => b.textContent === text)!

test('every capture opens in crop mode with the frame at full crop, and the hint follows the mode', async () => {
  mockMedia(true)
  const stage = await openEditor()
  assert.ok(stage)
  assert.equal(document.querySelector('.mshot-hint')?.textContent, '拖曳邊角裁切')
  assert.equal(btnByText('裁切').getAttribute('aria-pressed'), 'true')
  assert.ok(document.querySelector('.mshot-crop-frame'), 'frame drawn even at full crop')
  assert.equal(document.querySelectorAll('[data-crop-handle]').length, 8)
  await act(async () => {
    btnByText('畫框').click()
  })
  assert.equal(document.querySelector('.mshot-hint')?.textContent, '拖曳畫面畫框標記')
  assert.equal(document.querySelector('.mshot-crop-frame'), null, 'box mode at full crop has no frame')
  await act(async () => {
    btnByText('裁切').click()
  })
  assert.equal(document.querySelector('.mshot-hint')?.textContent, '拖曳邊角裁切')
  await act(async () => {
    btnByText('取消').click()
  })
  assert.equal(document.querySelector('.mshot-overlay'), null)
  await act(async () => {
    document.body.dispatchEvent(ptr('pointerdown', 120, 220))
    document.body.dispatchEvent(ptr('pointerup', 120, 220))
    document.body.dispatchEvent(ptr('pointerdown', 120, 220))
    document.body.dispatchEvent(ptr('pointerup', 120, 220))
  })
  assert.ok(document.querySelector('.mshot-overlay'), 'second capture reopened')
  assert.equal(btnByText('裁切').getAttribute('aria-pressed'), 'true', 'second capture also defaults to crop')
  assert.ok(document.querySelector('.mshot-crop-frame'))
})

test('a small crop hides the side bars but keeps corners grabbable', async () => {
  mockMedia(true)
  const stage = await openEditor()
  await act(async () => {
    stage.dispatchEvent(ptr('pointerdown', 0, 0, 5))
    stage.dispatchEvent(ptr('pointermove', 184, 368, 5))
    stage.dispatchEvent(ptr('pointerup', 184, 368, 5))
  })
  assert.equal(document.querySelector('[data-crop-handle="n"]'), null, 'top side bar hidden on a short side')
  assert.equal(document.querySelector('[data-crop-handle="s"]'), null)
  assert.equal(document.querySelector('[data-crop-handle="e"]'), null)
  assert.equal(document.querySelector('[data-crop-handle="w"]'), null)
  assert.ok(document.querySelector('[data-crop-handle="nw"]'), 'corners stay')
  assert.ok(document.querySelector('[data-crop-handle="se"]'))
  await act(async () => {
    stage.dispatchEvent(ptr('pointerdown', 184, 368, 6))
    stage.dispatchEvent(ptr('pointermove', 100, 200, 6))
    stage.dispatchEvent(ptr('pointerup', 100, 200, 6))
  })
  const frame = document.querySelector<HTMLDivElement>('.mshot-crop-frame')!
  assert.ok(Math.abs(parseFloat(frame.style.width) - 50) < 0.01, 'corner still draggable after sides are hidden')
})

test('saving without touching anything keeps the full picture', async () => {
  mockMedia(true)
  await openEditor()
  const g = globalThis as unknown as { __shotCrop?: CropRect }
  delete g.__shotCrop
  await act(async () => {
    btnByText('放進暫存區').click()
  })
  await act(async () => {})
  assert.deepEqual(g.__shotCrop, { x: 0, y: 0, w: 1, h: 1 })
})

test('dismissing the phone screenshot cannot leave an inactive header tab hovered on touch', () => {
  const css = readFileSync(new URL('../styles.css', import.meta.url), 'utf8')
  const hover = ".tab:not([aria-selected='true']):hover:not(:disabled)"
  const desktop = css.match(/@media \(hover: hover\)\s*\{\s*:where\(\.main-head > \.tabs\) > [^}]+\}\s*\}/)?.[0]
  assert.ok(desktop?.includes(hover))
  assert.ok(desktop?.includes('background: var(--btn-ghost-bg-hover)'))
  assert.ok(css.includes(hover + ':not(:where(.main-head > .tabs > .tab))'))
  assert.ok(!css.includes(hover + ','))
})

test('two-finger tap on an open menu button captures without clicking or closing menu, and closing editor keeps menu open', async () => {
  mockMedia(true)
  let menuClicks = 0
  let captured = 0
  let menuOpenDuringCapture = false

  function Harness() {
    const [open, setOpen] = useState(true)
    const wrap = useRef<HTMLDivElement>(null)
    useDismiss(open, wrap, () => setOpen(false))
    return (
      <>
        <div ref={wrap} className="test-menu-wrap">
          {open ? (
            <div className="head-menu" role="menu">
              <button
                type="button"
                className="head-menu-item"
                onClick={() => {
                  menuClicks += 1
                }}
              >
                Action
              </button>
            </div>
          ) : null}
        </div>
        <MobileScreenshot
          capture={async () => {
            captured += 1
            menuOpenDuringCapture = document.querySelector('.head-menu') !== null
            return fakeCanvas()
          }}
        />
      </>
    )
  }

  await mount(<Harness />)
  const item = document.querySelector<HTMLButtonElement>('.head-menu-item')!
  assert.ok(item)

  await act(async () => {
    item.dispatchEvent(ptr('pointerdown', 100, 120, 11))
    item.dispatchEvent(ptr('pointerdown', 180, 120, 12))
    item.dispatchEvent(ptr('pointerup', 100, 120, 11))
    item.dispatchEvent(ptr('pointerup', 180, 120, 12))
    item.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true }))
    item.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
  })

  assert.equal(captured, 1)
  assert.equal(menuOpenDuringCapture, true)
  assert.equal(menuClicks, 0)
  assert.ok(document.querySelector('.mshot-overlay'))
  assert.ok(document.querySelector('.head-menu'))

  await act(async () => {
    btnByText('取消').click()
  })
  assert.equal(document.querySelector('.mshot-overlay'), null)
  assert.ok(document.querySelector('.head-menu'), 'menu stays open after closing editor')

  await act(async () => {
    item.dispatchEvent(ptr('pointerdown', 100, 120, 13))
    item.dispatchEvent(ptr('pointerup', 100, 120, 13))
    item.click()
  })
  assert.equal(menuClicks, 1, 'ordinary quick tap afterwards still works')
})

test('two-finger tap on drawer scrim captures with drawer open and leaves drawer open after closing editor', async () => {
  mockMedia(true)
  let captured = 0
  let drawerOpenDuringCapture = false

  function DrawerHarness() {
    const [open, setOpen] = useState(true)
    const drawerRef = useRef<HTMLDivElement>(null)
    useDialogFocus(open, drawerRef)
    return (
      <>
        {open ? (
          <>
            <div ref={drawerRef} className="sidebar" role="dialog" aria-modal="true">
              <button type="button" className="drawer-item">
                Bot A
              </button>
            </div>
            <button type="button" className="scrim" onClick={() => setOpen(false)}>
              close
            </button>
          </>
        ) : null}
        <MobileScreenshot
          capture={async () => {
            captured += 1
            drawerOpenDuringCapture = document.querySelector('.sidebar') !== null
            return fakeCanvas()
          }}
        />
      </>
    )
  }

  await mount(<DrawerHarness />)
  const scrim = document.querySelector<HTMLButtonElement>('.scrim')!

  await act(async () => {
    scrim.dispatchEvent(ptr('pointerdown', 320, 200, 21))
    scrim.dispatchEvent(ptr('pointerdown', 340, 260, 22))
    scrim.dispatchEvent(ptr('pointerup', 320, 200, 21))
    scrim.dispatchEvent(ptr('pointerup', 340, 260, 22))
    scrim.dispatchEvent(new MouseEvent('click', { bubbles: true, cancelable: true }))
  })

  assert.equal(captured, 1)
  assert.equal(drawerOpenDuringCapture, true)
  assert.ok(document.querySelector('.mshot-overlay'))
  assert.ok(document.querySelector('.sidebar'))

  await act(async () => {
    btnByText('取消').click()
  })
  assert.equal(document.querySelector('.mshot-overlay'), null)
  assert.ok(document.querySelector('.sidebar'), 'drawer stays open after closing editor')
})

test('two-finger tap on hold-to-confirm button cancels press-and-hold and ignores image viewer', async () => {
  mockMedia(true)
  let confirmed = 0
  let captured = 0

  function HoldHarness() {
    const hold = useHoldToConfirm(() => {
      confirmed += 1
    })
    return (
      <>
        <button type="button" className="hold-btn" data-holding={hold.holding ? '1' : '0'} data-hint={hold.showHint ? '1' : '0'} {...hold.bind}>
          Hang up
        </button>
        <div className="image-viewer">
          <img alt="preview" />
        </div>
        <MobileScreenshot
          capture={async () => {
            captured += 1
            return fakeCanvas()
          }}
        />
      </>
    )
  }

  await mount(<HoldHarness />)
  const img = document.querySelector('.image-viewer img')!
  await act(async () => {
    img.dispatchEvent(ptr('pointerdown', 100, 100, 31))
    img.dispatchEvent(ptr('pointerdown', 200, 100, 32))
    img.dispatchEvent(ptr('pointerup', 100, 100, 31))
    img.dispatchEvent(ptr('pointerup', 200, 100, 32))
  })
  assert.equal(captured, 0, 'image viewer must not trigger two-finger screenshot')

  const holdBtn = document.querySelector<HTMLButtonElement>('.hold-btn')!
  await act(async () => {
    holdBtn.dispatchEvent(ptr('pointerdown', 100, 300, 33))
    holdBtn.dispatchEvent(ptr('pointerdown', 160, 300, 34))
    holdBtn.dispatchEvent(ptr('pointerup', 100, 300, 33))
    holdBtn.dispatchEvent(ptr('pointerup', 160, 300, 34))
  })
  assert.equal(captured, 1)
  assert.equal(confirmed, 0)
  assert.equal(holdBtn.dataset.holding, '0')
  assert.equal(holdBtn.dataset.hint, '0')
})

test('capture starting while a finger is down resets two-finger detector so later two-finger tap works', async () => {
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

  await act(async () => {
    document.body.dispatchEvent(ptr('pointerdown', 300, 300, 42))
    const mousePtr = (type: string) =>
      new PointerEvent(type, { bubbles: true, clientX: 120, clientY: 220, pointerId: 41, isPrimary: true, pointerType: 'mouse' })
    document.body.dispatchEvent(mousePtr('pointerdown'))
    document.body.dispatchEvent(mousePtr('pointerup'))
    document.body.dispatchEvent(mousePtr('pointerdown'))
    document.body.dispatchEvent(mousePtr('pointerup'))
  })
  assert.equal(captured, 1)
  assert.ok(document.querySelector('.mshot-overlay'))

  await act(async () => {
    document.body.dispatchEvent(ptr('pointerup', 300, 300, 42))
    btnByText('取消').click()
  })
  assert.equal(document.querySelector('.mshot-overlay'), null)

  await act(async () => {
    document.body.dispatchEvent(ptr('pointerdown', 100, 150, 43))
    document.body.dispatchEvent(ptr('pointerdown', 200, 150, 44))
    document.body.dispatchEvent(ptr('pointerup', 100, 150, 43))
    document.body.dispatchEvent(ptr('pointerup', 200, 150, 44))
  })
  assert.equal(captured, 2)
  assert.ok(document.querySelector('.mshot-overlay'))
})
