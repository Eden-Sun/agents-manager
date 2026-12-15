import test from 'node:test'
import assert from 'node:assert/strict'
import { createQuadTapDetector, normalizeRect, screenshotFileName } from './mobileScreenshot'

test('quad-tap triggers on 4 rapid taps within window and radius', () => {
  let now = 1000
  let triggered = 0
  const d = createQuadTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })

  for (let i = 0; i < 4; i++) {
    d.onPointerDown({ x: 100 + i * 4, y: 200, pointerId: 1 })
    d.onPointerUp({ x: 100 + i * 4, y: 200, pointerId: 1 })
    now += 150
  }
  assert.equal(triggered, 1)

  for (let i = 0; i < 3; i++) {
    d.onPointerDown({ x: 100, y: 200, pointerId: 1 })
    d.onPointerUp({ x: 100, y: 200, pointerId: 1 })
    now += 100
  }
  assert.equal(triggered, 1)
})

test('quad-tap resets on slow interval, large drift, or drag', () => {
  let now = 1000
  let triggered = 0
  const d = createQuadTapDetector({ now: () => now, onTrigger: () => { triggered += 1 } })

  for (let i = 0; i < 3; i++) {
    d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
    d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
    now += 100
  }
  now += 600
  d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
  d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
  assert.equal(triggered, 0)

  d.reset()
  for (let i = 0; i < 3; i++) {
    d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
    d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
    now += 100
  }
  d.onPointerDown({ x: 200, y: 50, pointerId: 1 })
  d.onPointerUp({ x: 200, y: 50, pointerId: 1 })
  assert.equal(triggered, 0)

  d.reset()
  for (let i = 0; i < 3; i++) {
    d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
    d.onPointerUp({ x: 50, y: 50, pointerId: 1 })
    now += 100
  }
  d.onPointerDown({ x: 50, y: 50, pointerId: 1 })
  d.onPointerMove({ x: 50, y: 90, pointerId: 1 })
  d.onPointerUp({ x: 50, y: 90, pointerId: 1 })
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
