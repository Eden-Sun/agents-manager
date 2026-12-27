import test from 'node:test'
import assert from 'node:assert/strict'
import {
  FULL_CROP,
  MIN_CROP,
  applyCropDrag,
  clampBoxToCrop,
  clampCrop,
  createQuadTapDetector,
  createTwoFingerTapDetector,
  cropSourceRect,
  isIgnoredTapTarget,
  isTwoFingerExcludedTarget,
  normalizeRect,
  pickBackgroundColor,
  renderAnnotatedScreenshot,
  screenshotFileName,
} from './mobileScreenshot'
import type { CropRect } from './mobileScreenshot'

test('double-tap triggers on 2 rapid taps within window and radius, 1 tap does not', () => {
  let now = 1000
  let triggered = 0
  const d = createQuadTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })

  d.onPointerDown({ x: 100, y: 200, pointerId: 1 })
  d.onPointerUp({ x: 100, y: 200, pointerId: 1 })
  assert.equal(triggered, 0)

  now += 150
  d.onPointerDown({ x: 104, y: 200, pointerId: 1 })
  d.onPointerUp({ x: 104, y: 200, pointerId: 1 })
  assert.equal(triggered, 1)

  d.onPointerDown({ x: 100, y: 200, pointerId: 1 })
  d.onPointerUp({ x: 100, y: 200, pointerId: 1 })
  assert.equal(triggered, 1)
})

test('double-tap resets on slow interval, large drift, or drag', () => {
  let now = 1000
  let triggered = 0
  const d = createQuadTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })

  d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
  d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
  now += 400
  d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
  d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
  assert.equal(triggered, 0)

  d.reset()
  d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
  d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
  now += 100
  d.onPointerDown({ x: 200, y: 50, pointerId: 1 })
  d.onPointerUp({ x: 200, y: 50, pointerId: 1 })
  assert.equal(triggered, 0)

  d.reset()
  d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
  d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
  now += 100
  d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
  d.onPointerMove({ x: 50, y: 90, pointerId: 1 })
  d.onPointerUp({ x: 50, y: 90, pointerId: 1 })
  assert.equal(triggered, 0)
})

test('double-tap ignores interactive targets', () => {
  let now = 1000
  let triggered = 0
  const d = createQuadTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })
  const buttonTarget = {
    closest: (sel: string) => (sel.includes('button') ? {} : null),
  } as unknown as EventTarget
  assert.equal(isIgnoredTapTarget(buttonTarget), true)
  assert.equal(isIgnoredTapTarget(null), false)

  for (let i = 0; i < 2; i++) {
    d.onPointerDown({ x: 100, y: 200, pointerId: 1, target: buttonTarget })
    d.onPointerUp({ x: 100, y: 200, pointerId: 1, target: buttonTarget })
    now += 100
  }
  assert.equal(triggered, 0)

  d.onPointerDown({ x: 100, y: 200, pointerId: 1 })
  d.onPointerUp({ x: 100, y: 200, pointerId: 1 })
  now += 100
  d.onPointerDown({ x: 100, y: 200, pointerId: 1, target: buttonTarget })
  d.onPointerUp({ x: 100, y: 200, pointerId: 1, target: buttonTarget })
  assert.equal(triggered, 0)
})

test('normalizeRect clamps and rejects tiny boxes', () => {
  assert.equal(normalizeRect(0.1, 0.1, 0.105, 0.105, '#ff3b30'), null)
  const box = normalizeRect(0.8, 0.7, 0.2, 0.1, '#ffcc00')
  assert.ok(box)
  assert.equal(Math.round(box.x * 100), 20)
  assert.equal(Math.round(box.y * 100), 10)
  assert.equal(Math.round(box.w * 100), 60)
  assert.equal(Math.round(box.h * 100), 60)
  assert.equal(box.color, '#ffcc00')
})

test('screenshotFileName formats timestamped JPG name', () => {
  const name = screenshotFileName(new Date(2026, 11, 15, 9, 5, 3))
  assert.equal(name, 'screenshot-20261215-090503.jpg')
})

test('applyCropDrag handles corners, edges and move with clamping', () => {
  const start = { x: 0, y: 0 }

  const nw = applyCropDrag(FULL_CROP, 'nw', start, { x: 0.2, y: 0.25 })
  assert.equal(Math.round(nw.x * 100), 20)
  assert.equal(Math.round(nw.y * 100), 25)
  assert.equal(Math.round(nw.w * 100), 80)
  assert.equal(Math.round(nw.h * 100), 75)

  const se = applyCropDrag(FULL_CROP, 'se', { x: 1, y: 1 }, { x: 0.6, y: 0.5 })
  assert.equal(Math.round(se.w * 100), 60)
  assert.equal(Math.round(se.h * 100), 50)

  const e = applyCropDrag({ x: 0.1, y: 0.1, w: 0.5, h: 0.4 }, 'e', { x: 0.6, y: 0.3 }, { x: 0.4, y: 0.3 })
  assert.equal(Math.round(e.w * 100), 30)
  assert.equal(e.y, 0.1)

  const n = applyCropDrag({ x: 0.1, y: 0.1, w: 0.5, h: 0.4 }, 'n', { x: 0.3, y: 0.1 }, { x: 0.3, y: 0.3 })
  assert.equal(Math.round(n.y * 100), 30)
  assert.equal(Math.round(n.h * 100), 20)

  const move = applyCropDrag({ x: 0.1, y: 0.1, w: 0.5, h: 0.4 }, 'move', { x: 0.3, y: 0.3 }, { x: 0.9, y: 0.9 })
  assert.equal(Math.round(move.x * 100), 50)
  assert.equal(Math.round(move.y * 100), 60)

  const clamped = applyCropDrag(FULL_CROP, 'nw', start, { x: 2, y: 2 })
  assert.ok(clamped.w >= MIN_CROP - 1e-9)
  assert.ok(clamped.h >= MIN_CROP - 1e-9)
  assert.ok(clamped.x + clamped.w <= 1 + 1e-9)

  const neg = applyCropDrag(FULL_CROP, 'se', { x: 1, y: 1 }, { x: -1, y: -1 })
  assert.ok(neg.w >= MIN_CROP - 1e-9)
  assert.ok(neg.x >= 0 && neg.y >= 0)
})

test('clampCrop enforces minimum size and bounds', () => {
  const c = clampCrop({ x: 0.95, y: -0.5, w: 0.01, h: 2 })
  assert.ok(c.w >= MIN_CROP)
  assert.equal(c.h, 1)
  assert.equal(c.y, 0)
  assert.ok(c.x + c.w <= 1 + 1e-9)
})

test('clampBoxToCrop intersects box with crop rect', () => {
  const crop: CropRect = { x: 0.2, y: 0.2, w: 0.5, h: 0.5 }
  const box = clampBoxToCrop({ x: 0, y: 0, w: 0.5, h: 0.5, color: '#ff3b30' }, crop)!
  assert.equal(Math.round(box.x * 100), 20)
  assert.equal(Math.round(box.w * 100), 30)
  assert.equal(clampBoxToCrop({ x: 0, y: 0, w: 0.1, h: 0.1, color: '#fff' }, crop), null)
})

test('cropSourceRect maps normalized crop to source pixels', () => {
  const r = cropSourceRect(390, 844, { x: 0.25, y: 0.5, w: 0.5, h: 0.25 })
  assert.equal(r.sx, 98)
  assert.equal(r.sy, 422)
  assert.equal(r.sw, 195)
  assert.equal(r.sh, 211)
})

test('pickBackgroundColor skips transparent and falls back by theme', () => {
  assert.equal(pickBackgroundColor(['rgba(0, 0, 0, 0)', 'rgb(250, 250, 250)'], true), 'rgb(250, 250, 250)')
  assert.equal(pickBackgroundColor(['rgba(0, 0, 0, 0)'], true), '#ffffff')
  assert.equal(pickBackgroundColor(['', 'transparent'], true), '#ffffff')
  assert.equal(pickBackgroundColor(['rgba(0, 0, 0, 0)'], false), '#111111')
  assert.equal(pickBackgroundColor(['#123456'], false), '#123456')
})

test('renderAnnotatedScreenshot crops, shifts boxes and encodes jpeg', async () => {
  const calls: { draw: unknown[][]; rects: number[][]; fill: number[]; mime: string; quality?: number } = { draw: [], rects: [], fill: [], mime: '' }
  const fakeCtx = {
    drawImage: (...args: unknown[]) => calls.draw.push(args),
    fillRect: (...args: number[]) => calls.fill.push(...args),
    fillStyle: '',
    save: () => {},
    restore: () => {},
    strokeRect: (...args: number[]) => calls.rects.push(args),
    lineWidth: 0,
    strokeStyle: '',
    shadowColor: '',
    shadowBlur: 0,
  }
  const realDoc = globalThis.document
  ;(globalThis as unknown as { document: unknown }).document = {
    createElement: () => ({
      width: 0,
      height: 0,
      getContext: () => fakeCtx,
      toBlob: (cb: (b: Blob | null) => void, mime: string, quality?: number) => {
        calls.mime = mime
        calls.quality = quality
        cb(new Blob(['x'], { type: mime }))
      },
    }),
  }
  try {
    const source = { width: 400, height: 800 } as HTMLCanvasElement
    const file = await renderAnnotatedScreenshot(
      source,
      [{ x: 0.3, y: 0.6, w: 0.2, h: 0.1, color: '#ff3b30' }],
      { x: 0.25, y: 0.5, w: 0.5, h: 0.25 },
    )
    assert.equal(file.type, 'image/jpeg')
    assert.match(file.name, /^screenshot-\d{8}-\d{6}\.jpg$/)
    assert.equal(calls.mime, 'image/jpeg')
    assert.equal(calls.quality, 0.9)
    assert.deepEqual(calls.fill, [0, 0, 200, 200])
    assert.deepEqual(calls.draw[0].slice(1), [100, 400, 200, 200, 0, 0, 200, 200])
    assert.equal(calls.rects.length, 1)
    assert.equal(calls.rects[0][0], 20)
    assert.equal(calls.rects[0][1], 80)
    assert.equal(calls.rects[0][2], 80)
    assert.equal(calls.rects[0][3], 80)
  } finally {
    ;(globalThis as unknown as { document: unknown }).document = realDoc
  }
})

test('two-finger tap triggers when both fingers down within 150ms, up within 350ms, move <= 12px', () => {
  let now = 1000
  let triggered = 0
  const d = createTwoFingerTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })

  const r1 = d.onPointerDown({ x: 100, y: 200, pointerId: 1, pointerType: 'touch' })
  assert.equal(r1.engaged, false)
  now += 150
  const r2 = d.onPointerDown({ x: 200, y: 200, pointerId: 2, pointerType: 'touch' })
  assert.equal(r2.engaged, true)
  assert.equal(r2.firstPointerId, 1)
  assert.equal(d.isEngaged(), true)

  d.onPointerMove({ x: 108, y: 208, pointerId: 1, pointerType: 'touch' })
  now += 100
  const u1 = d.onPointerUp({ x: 108, y: 208, pointerId: 1, pointerType: 'touch' })
  assert.equal(u1.suppress, true)
  assert.equal(u1.triggered, false)
  now += 100
  const u2 = d.onPointerUp({ x: 205, y: 205, pointerId: 2, pointerType: 'touch' })
  assert.equal(u2.suppress, true)
  assert.equal(u2.triggered, true)
  assert.equal(triggered, 1)
})

test('two-finger tap rejects slow second finger, slow release, movement > 12px, third finger, pinch/scroll, cancel, and single/sequential taps', () => {
  let now = 1000
  let triggered = 0
  const d = createTwoFingerTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })

  d.onPointerDown({ x: 100, y: 200, pointerId: 1, pointerType: 'touch' })
  now += 151
  assert.equal(d.onPointerDown({ x: 200, y: 200, pointerId: 2, pointerType: 'touch' }).engaged, false)
  now += 20
  d.onPointerUp({ x: 100, y: 200, pointerId: 1, pointerType: 'touch' })
  d.onPointerUp({ x: 200, y: 200, pointerId: 2, pointerType: 'touch' })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 200, pointerId: 3, pointerType: 'touch' })
  now += 50
  d.onPointerDown({ x: 200, y: 200, pointerId: 4, pointerType: 'touch' })
  now += 301
  d.onPointerUp({ x: 100, y: 200, pointerId: 3, pointerType: 'touch' })
  d.onPointerUp({ x: 200, y: 200, pointerId: 4, pointerType: 'touch' })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 200, pointerId: 5, pointerType: 'touch' })
  now += 40
  d.onPointerDown({ x: 200, y: 200, pointerId: 6, pointerType: 'touch' })
  d.onPointerMove({ x: 113, y: 200, pointerId: 5, pointerType: 'touch' })
  d.onPointerUp({ x: 113, y: 200, pointerId: 5, pointerType: 'touch' })
  d.onPointerUp({ x: 200, y: 200, pointerId: 6, pointerType: 'touch' })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 200, pointerId: 7, pointerType: 'touch' })
  now += 30
  d.onPointerDown({ x: 200, y: 200, pointerId: 8, pointerType: 'touch' })
  now += 20
  d.onPointerDown({ x: 250, y: 250, pointerId: 9, pointerType: 'touch' })
  d.onPointerUp({ x: 100, y: 200, pointerId: 7, pointerType: 'touch' })
  d.onPointerUp({ x: 200, y: 200, pointerId: 8, pointerType: 'touch' })
  d.onPointerUp({ x: 250, y: 250, pointerId: 9, pointerType: 'touch' })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 200, pointerId: 10, pointerType: 'touch' })
  now += 30
  d.onPointerDown({ x: 200, y: 200, pointerId: 11, pointerType: 'touch' })
  d.onPointerCancel(10)
  d.onPointerUp({ x: 200, y: 200, pointerId: 11, pointerType: 'touch' })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 200, pointerId: 12, pointerType: 'touch' })
  now += 30
  d.onPointerUp({ x: 100, y: 200, pointerId: 12, pointerType: 'touch' })
  now += 20
  d.onPointerDown({ x: 200, y: 200, pointerId: 13, pointerType: 'touch' })
  now += 30
  d.onPointerUp({ x: 200, y: 200, pointerId: 13, pointerType: 'touch' })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 200, pointerId: 14, pointerType: 'mouse' })
  d.onPointerDown({ x: 200, y: 200, pointerId: 15, pointerType: 'mouse' })
  d.onPointerUp({ x: 100, y: 200, pointerId: 14, pointerType: 'mouse' })
  d.onPointerUp({ x: 200, y: 200, pointerId: 15, pointerType: 'mouse' })
  assert.equal(triggered, 0)
})

test('two-finger tap excludes screenshot overlay and image viewer but allows buttons', () => {
  let now = 1000
  let triggered = 0
  const d = createTwoFingerTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })
  const makeTarget = (match: string) =>
    ({ closest: (sel: string) => (sel.includes(match) ? {} : null) }) as unknown as EventTarget

  const btn = makeTarget('button')
  const viewer = makeTarget('.image-viewer')
  const overlay = makeTarget('data-screenshot-overlay')

  assert.equal(isTwoFingerExcludedTarget(btn), false)
  assert.equal(isTwoFingerExcludedTarget(viewer), true)
  assert.equal(isTwoFingerExcludedTarget(overlay), true)

  d.onPointerDown({ x: 100, y: 100, pointerId: 1, target: viewer })
  now += 20
  d.onPointerDown({ x: 150, y: 100, pointerId: 2, target: viewer })
  d.onPointerUp({ x: 100, y: 100, pointerId: 1, target: viewer })
  d.onPointerUp({ x: 150, y: 100, pointerId: 2, target: viewer })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 100, pointerId: 3, target: overlay })
  now += 20
  d.onPointerDown({ x: 150, y: 100, pointerId: 4, target: overlay })
  d.onPointerUp({ x: 100, y: 100, pointerId: 3, target: overlay })
  d.onPointerUp({ x: 150, y: 100, pointerId: 4, target: overlay })
  assert.equal(triggered, 0)

  now += 500
  d.onPointerDown({ x: 100, y: 100, pointerId: 5, target: btn })
  now += 20
  d.onPointerDown({ x: 150, y: 100, pointerId: 6, target: btn })
  d.onPointerUp({ x: 100, y: 100, pointerId: 5, target: btn })
  d.onPointerUp({ x: 150, y: 100, pointerId: 6, target: btn })
  assert.equal(triggered, 1)
})

test('two-finger tap drops stale active pointers older than 2s on the next first finger', () => {
  let now = 1000
  let triggered = 0
  const d = createTwoFingerTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })

  d.onPointerDown({ x: 100, y: 100, pointerId: 1, pointerType: 'touch' })
  now += 500
  d.onPointerDown({ x: 180, y: 100, pointerId: 2, pointerType: 'touch' })
  d.onPointerUp({ x: 180, y: 100, pointerId: 2, pointerType: 'touch' })
  assert.equal(triggered, 0)

  now += 2001
  assert.equal(d.onPointerDown({ x: 100, y: 200, pointerId: 3, pointerType: 'touch' }).engaged, false)
  now += 40
  assert.equal(d.onPointerDown({ x: 200, y: 200, pointerId: 4, pointerType: 'touch' }).engaged, true)
  now += 60
  d.onPointerUp({ x: 100, y: 200, pointerId: 3, pointerType: 'touch' })
  d.onPointerUp({ x: 200, y: 200, pointerId: 4, pointerType: 'touch' })
  assert.equal(triggered, 1)
})
