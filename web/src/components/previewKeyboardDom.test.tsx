import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { previewKeyboardFrame } from '../store/mobilePreview'
import { useViewportPin } from '../hooks/useViewportPin'
import PreviewKeyboard from './PreviewKeyboard'

before(setupDom)
afterEach(unmountAll)
after(teardownDom)

function Preview({ frame }: { frame: Element }) {
  const setHeight = useViewportPin()
  return <>
    <input /><textarea /><input type="checkbox" /><input readOnly /><input inputMode="none" /><button />
    <PreviewKeyboard frame={frame} onHeight={setHeight} />
  </>
}

test('keyboard requires both the preview flag and the preview iframe', () => {
  const frame = document.createElement('iframe')
  assert.equal(previewKeyboardFrame(true, frame), null)
  frame.className = 'mp-frame'
  assert.equal(previewKeyboardFrame(false, frame), null)
  assert.equal(previewKeyboardFrame(true, null), null)
  assert.ok(previewKeyboardFrame(true, frame))
})

for (const [width, height, visible] of [[393, 852, 516], [834, 1194, 834], [1194, 834, 434]]) {
  test(`preview keyboard pins ${width}×${height} and follows editable focus`, async () => {
    Object.defineProperties(window, {
      innerWidth: { value: width, configurable: true },
      innerHeight: { value: height, configurable: true },
    })
    const frame = document.createElement('iframe')
    frame.dataset.keyboard = 'on'
    const host = await mount(<Preview frame={frame} />)
    const root = document.documentElement
    const field = host.querySelector('input')!
    const area = host.querySelector('textarea')!
    const open = () => !!document.querySelector('.preview-keyboard.open')
    assert.ok(!open())
    await act(async () => field.focus())
    assert.ok(open())
    assert.equal(root.style.getPropertyValue('--vvh'), visible + 'px')
    assert.equal(root.dataset.kbOpen, '1')
    await act(async () => area.focus())
    assert.ok(open())
    const key = document.querySelector('.pk-keys span')!
    assert.equal(key.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true })), false)
    assert.ok(document.activeElement === area)
    await act(async () => document.querySelector<HTMLButtonElement>('.pk-bar button')!.click())
    assert.ok(!open())
    assert.equal(root.dataset.kbOpen, undefined)
    for (const el of host.querySelectorAll<HTMLElement>('input:not(:first-child), button')) {
      await act(async () => el.focus())
      assert.ok(!open())
    }
    await act(async () => field.focus())
    await act(async () => {
      frame.dataset.keyboard = 'off'
      await new Promise(resolve => setTimeout(resolve, 10))
    })
    assert.ok(!open())
    assert.equal(root.dataset.kbOpen, undefined)
  })
}
