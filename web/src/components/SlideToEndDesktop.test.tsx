import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setDesktopPointerForTest, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { installManualTimers } from '../testing/manualTimers'
import { SlideToEnd } from './SlideToEnd'

before(setupDom)
afterEach(async () => {
  await unmountAll()
  setDesktopPointerForTest(false)
})
after(teardownDom)

async function settled(run: () => Promise<void>) {
  const timers = installManualTimers()
  try {
    await run()
    await act(async () => { await timers.clock.advance(500) })
  } finally {
    timers.restore()
  }
}

async function setup(desktop: boolean) {
  setDesktopPointerForTest(desktop)
  let calls = 0
  let muted = 0
  const root = await mount(<div>
    <SlideToEnd className="hangup" icon={null} onConfirm={() => { calls++ }} />
    <button onClick={() => { muted++ }}>Mute</button>
  </div>)
  const button = root.querySelector<HTMLButtonElement>('button.hangup')!
  const mute = root.querySelector<HTMLButtonElement>('button:not(.hangup)')!
  button.getBoundingClientRect = () => ({ left: 10, top: 0, height: 40 } as DOMRect)
  button.parentElement!.getBoundingClientRect = () => ({ left: 10, top: 0, right: 250 } as DOMRect)
  const pointer = (type: string, delta = 0, y = 20) => act(async () => {
    button.dispatchEvent(new PointerEvent(type, { pointerId: 1, clientY: y, clientX: 30 + delta, pointerType: desktop ? 'mouse' : 'touch', isPrimary: true, bubbles: true, button: 0 }))
  })
  const click = (detail: number, target: HTMLElement = button) => act(async () => {
    target.dispatchEvent(new MouseEvent('click', { bubbles: true, detail }))
  })
  return {
    button,
    mute,
    pointer,
    click,
    calls: () => calls,
    muted: () => muted,
    track: () => root.querySelector('.slide-track'),
    confirm: () => root.querySelector<HTMLButtonElement>('.slide-track .slide-confirm'),
  }
}

test('desktop: one click ends at once, with a plain label and no slide track', async () => {
  const { button, pointer, click, calls, track } = await setup(true)
  assert.equal(button.getAttribute('aria-label'), '掛斷')
  assert.equal(button.title, '掛斷')
  assert.equal(button.querySelector('.slide-icon')?.textContent, '')
  await pointer('pointerdown')
  await pointer('pointermove', 200)
  await pointer('pointerup', 200)
  assert.equal(track(), null)
  assert.equal(calls(), 0)
  await settled(() => click(1))
  assert.equal(calls(), 1)
  assert.equal(track(), null)
})

test('desktop: a double click ends once and the second click does not reach what is under the pointer', async () => {
  const { button, mute, click, calls, muted } = await setup(true)
  const timers = installManualTimers()
  try {
    await click(1)
    await click(2)
    await click(2, mute)
    assert.equal(calls(), 1)
    assert.equal(muted(), 0)
    await act(async () => { await timers.clock.advance(500) })
    await click(1, mute)
    assert.equal(muted(), 1)
    assert.equal(calls(), 1)
    assert.equal(button.disabled, false)
  } finally {
    timers.restore()
  }
})

test('desktop: keyboard activation on the focused button ends at once', async () => {
  const { button, click, calls, track } = await setup(true)
  button.focus()
  assert.equal(document.activeElement, button)
  await settled(() => click(0))
  assert.equal(calls(), 1)
  assert.equal(track(), null)
})

test('desktop: disabled does not end', async () => {
  setDesktopPointerForTest(true)
  let calls = 0
  const root = await mount(<SlideToEnd className="hangup" icon={null} disabled onConfirm={() => { calls++ }} />)
  const button = root.querySelector<HTMLButtonElement>('button')!
  assert.equal(button.disabled, true)
  await act(async () => { button.click() })
  assert.equal(calls, 0)
})

test('phone: slide to full travel still ends, and a tap still only opens the keyboard confirmation', async () => {
  const { pointer, click, calls, track, confirm, button } = await setup(false)
  assert.equal(button.getAttribute('aria-label'), '滑動掛斷')
  await pointer('pointerdown')
  await pointer('pointermove', 200)
  await pointer('pointerup', 200)
  assert.equal(calls(), 1)
  await click(0)
  assert.ok(confirm())
  assert.equal(calls(), 1)
  assert.equal(track()?.getAttribute('data-mode'), 'keyboard')
})

test('phone: a click with pointer detail does nothing on its own', async () => {
  const { click, calls, track } = await setup(false)
  await click(1)
  assert.equal(calls(), 0)
  assert.equal(track(), null)
})

test('touch tablet wider than 720px keeps the slide', async () => {
  const { pointer, click, calls, track, button } = await setup(false)
  assert.equal(button.getAttribute('aria-label'), '滑動掛斷')
  await pointer('pointerdown')
  await pointer('pointerup', 0)
  assert.equal(track()?.getAttribute('data-mode'), 'hint')
  await pointer('pointerdown')
  await pointer('pointermove', 200)
  await pointer('pointerup', 200)
  assert.equal(calls(), 1)
  await click(0)
  assert.ok(track()?.querySelector('.slide-confirm'))
  assert.equal(calls(), 1)
})

test('switching to desktop while a phone slide is open ends nothing, and the release does not confirm', async () => {
  const { pointer, click, calls, track, button } = await setup(false)
  await pointer('pointerdown')
  await pointer('pointermove', 200)
  assert.equal(track()?.getAttribute('data-mode'), 'drag')
  await act(async () => { setDesktopPointerForTest(true) })
  assert.equal(track(), null)
  assert.equal(button.getAttribute('aria-label'), '掛斷')
  await pointer('pointerup', 200)
  assert.equal(calls(), 0)
  await settled(() => click(1))
  assert.equal(calls(), 1)
})

test('switching to desktop while the keyboard confirmation is open removes it without ending', async () => {
  const { click, calls, track } = await setup(false)
  await click(0)
  assert.ok(track())
  await act(async () => { setDesktopPointerForTest(true) })
  assert.equal(track(), null)
  assert.equal(calls(), 0)
})

test('switching from desktop to phone restores the slide', async () => {
  const { pointer, calls, track, button } = await setup(true)
  await act(async () => { setDesktopPointerForTest(false) })
  assert.equal(button.getAttribute('aria-label'), '滑動掛斷')
  await pointer('pointerdown')
  assert.equal(track()?.getAttribute('data-mode'), 'drag')
  await pointer('pointerup', 0)
  assert.equal(calls(), 0)
})
