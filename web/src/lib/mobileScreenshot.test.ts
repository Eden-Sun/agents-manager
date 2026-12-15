import test from 'node:test'
import assert from 'node:assert/strict'
import {
  createQuadTapDetector,
  isIgnoredTapTarget,
  normalizeRect,
  screenshotFileName,
} from './mobileScreenshot'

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

test('screenshotFileName formats timestamped PNG name', () => {
  const name = screenshotFileName(new Date(2026, 11, 15, 9, 5, 3))
  assert.equal(name, 'screenshot-20261215-090503.png')
})
