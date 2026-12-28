import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { installManualTimers } from '../testing/manualTimers'
import { SlideToEnd } from './SlideToEnd'

before(setupDom)
afterEach(unmountAll)
after(teardownDom)

async function setup(disabled = false) {
  let calls = 0
  const root = await mount(<div><SlideToEnd className="hangup" icon={null} disabled={disabled} onConfirm={() => { calls++ }} /><button>Mute</button></div>)
  const button = root.querySelector('button')!
  button.getBoundingClientRect = () => ({ left: 10, top: 0, height: 40 } as DOMRect)
  button.parentElement!.getBoundingClientRect = () => ({ left: 10, top: 0, right: 250 } as DOMRect)
  const pointer = (type: string, delta = 0, id = 1) => act(async () => {
    const target = id === 1 ? button : button.parentElement!.lastElementChild!
    target.dispatchEvent(new PointerEvent(type, { pointerId: id, clientX: 30 + delta, pointerType: 'touch', isPrimary: id === 1, bubbles: true, button: 0 }))
  })
  return { button, pointer, calls: () => calls, track: () => root.querySelector('.slide-track') }
}

for (const percent of [70, 80, 100]) {
  test(`release at ${percent}% confirms only at or beyond 80%`, async () => {
    const { pointer, calls, track } = await setup()
    await pointer('pointerdown')
    await pointer('pointermove', percent * 2)
    assert.equal(track()?.querySelector<HTMLElement>('.slide-knob')?.style.transform, `translateX(${percent * 2}px)`)
    assert.equal(calls(), 0)
    await pointer('pointerup', percent * 2)
    await pointer('pointerup', percent * 2)
    assert.equal(calls(), percent >= 80 ? 1 : 0)
  })
}

for (const interruption of ['pointercancel', 'second pointer', 'visibilitychange']) {
  test(`${interruption} cancels even at full travel`, async () => {
    const { pointer, calls } = await setup()
    await pointer('pointerdown')
    await pointer('pointermove', 200)
    if (interruption === 'second pointer') await pointer('pointerdown', 0, 2)
    else if (interruption === 'visibilitychange') await act(async () => { document.dispatchEvent(new Event(interruption)) })
    else await pointer(interruption)
    await pointer('pointerup', 200)
    assert.equal(calls(), 0)
  })
}

test('tap gives a two second hint without ending', async () => {
  const { pointer, calls, track } = await setup()
  const timers = installManualTimers()
  try {
    await pointer('pointerdown')
    await pointer('pointerup')
    assert.equal(track()?.textContent, '滑到底掛斷')
    await act(async () => { await timers.clock.advance(2000) })
    assert.equal(track(), null)
    assert.equal(calls(), 0)
  } finally {
    timers.restore()
  }
})

test('keyboard activation focuses confirmation, Escape restores focus, second activation confirms', async () => {
  const { button, calls, track } = await setup()
  await act(async () => { button.click() })
  assert.equal(document.activeElement, track()?.querySelector('button'))
  await act(async () => { document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })) })
  assert.equal(document.activeElement, button)
  assert.equal(track(), null)
  assert.equal(calls(), 0)
  await act(async () => { button.click() })
  await act(async () => { track()?.querySelector('button')!.click() })
  assert.equal(calls(), 1)
})

test('disabled cannot start', async () => {
  const { button, pointer, track, calls } = await setup(true)
  await pointer('pointerdown')
  await pointer('pointerup', 200)
  button.click()
  assert.equal(track(), null)
  assert.equal(calls(), 0)
})
