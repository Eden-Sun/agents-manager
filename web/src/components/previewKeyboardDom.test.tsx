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
    localStorage.setItem('am.mobilePreview.keyboard', '0')
    Object.defineProperties(window, {
      innerWidth: { value: width, configurable: true },
      innerHeight: { value: height, configurable: true },
    })
    const frame = document.createElement('iframe')
    frame.dataset.keyboard = 'off'
    const host = await mount(<Preview frame={frame} />)
    const root = document.documentElement
    const field = host.querySelector('input')!
    const area = host.querySelector('textarea')!
    const open = () => !!document.querySelector('.preview-keyboard.open')
    assert.ok(!open())
    await act(async () => field.focus())
    assert.ok(open())
    assert.equal(frame.dataset.keyboard, 'on')
    assert.equal(root.style.getPropertyValue('--vvh'), visible + 'px')
    assert.equal(root.dataset.kbOpen, '1')
    await act(async () => area.focus())
    assert.ok(open())
    const key = document.querySelector('.pk-keys span')!
    assert.equal(key.dispatchEvent(new MouseEvent('mousedown', { bubbles: true, cancelable: true })), false)
    assert.ok(document.activeElement === area)
    await act(async () => document.querySelector<HTMLButtonElement>('.pk-bar button')!.click())
    assert.ok(!open())
    assert.equal(frame.dataset.keyboard, 'off')
    assert.equal(root.dataset.kbOpen, undefined)
    for (const el of host.querySelectorAll<HTMLElement>('input:not(:first-child), button')) {
      await act(async () => el.focus())
      assert.ok(!open())
    }
    await act(async () => field.focus())
    await act(async () => {
      frame.dataset.keyboard = 'hide'
      await new Promise(resolve => setTimeout(resolve, 10))
    })
    assert.ok(!open())
    assert.equal(frame.dataset.keyboard, 'off')
    assert.notEqual(document.activeElement, field)
    assert.equal(root.dataset.kbOpen, undefined)
    localStorage.removeItem('am.mobilePreview.keyboard')
  })
}

test('show command focuses .composer textarea with preventScroll, falls back to first visible field, or raises without focus', async () => {
  Object.defineProperties(window, {
    innerWidth: { value: 393, configurable: true },
    innerHeight: { value: 852, configurable: true },
  })
  const frame = document.createElement('iframe')
  frame.dataset.keyboard = 'off'
  function ChatPreview() {
    const setHeight = useViewportPin()
    return (
      <>
        <input className="other-input" />
        <div className="composer">
          <textarea className="chat-input" />
        </div>
        <PreviewKeyboard frame={frame} onHeight={setHeight} />
      </>
    )
  }
  const host = await mount(<ChatPreview />)
  const area = host.querySelector<HTMLTextAreaElement>('.chat-input')!
  let preventScroll: boolean | undefined
  const origFocus = area.focus.bind(area)
  area.focus = ((opts?: FocusOptions) => {
    preventScroll = opts?.preventScroll
    origFocus(opts)
  }) as typeof area.focus
  await act(async () => {
    frame.dataset.keyboard = 'show'
    await new Promise(resolve => setTimeout(resolve, 10))
  })
  assert.equal(document.activeElement, area)
  assert.equal(preventScroll, true)
  assert.equal(frame.dataset.keyboard, 'on')
  assert.ok(document.querySelector('.preview-keyboard.open'))
  assert.equal(document.documentElement.style.getPropertyValue('--vvh'), '516px')

  await unmountAll()
  assert.equal(document.documentElement.dataset.kbOpen, undefined)

  frame.dataset.keyboard = 'off'
  function NoFieldPreview() {
    const setHeight = useViewportPin()
    return (
      <>
        <div className="outside">settings</div>
        <PreviewKeyboard frame={frame} onHeight={setHeight} />
      </>
    )
  }
  const host2 = await mount(<NoFieldPreview />)
  await act(async () => {
    frame.dataset.keyboard = 'show'
    await new Promise(resolve => setTimeout(resolve, 10))
  })
  assert.ok(document.querySelector('.preview-keyboard.open'))
  assert.equal(frame.dataset.keyboard, 'on')
  await act(async () => {
    host2.querySelector('.outside')!.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
  })
  assert.equal(document.querySelector('.preview-keyboard.open'), null)
  assert.equal(frame.dataset.keyboard, 'off')
})

test('inert drawer input and off-screen input are ignored; terminal click, parent click, and keyboard button toggle work', async () => {
  Object.defineProperties(window, {
    innerWidth: { value: 393, configurable: true },
    innerHeight: { value: 852, configurable: true },
  })
  const parentDoc = document.implementation.createHTMLDocument('outer')
  const frame = parentDoc.createElement('iframe')
  frame.dataset.keyboard = 'off'
  const desktopArea = parentDoc.createElement('div')
  desktopArea.className = 'desktop-outside'
  const kbBtn = parentDoc.createElement('button')
  kbBtn.className = 'mp-keyboard-toggle'
  parentDoc.body.append(frame, desktopArea, kbBtn)

  function TerminalWithClosedDrawer() {
    const setHeight = useViewportPin()
    return (
      <>
        <aside className="sidebar" inert>
          <input className="drawer-search" />
        </aside>
        <input className="offscreen-input" />
        <div className="term-screen">terminal</div>
        <PreviewKeyboard frame={frame} onHeight={setHeight} />
      </>
    )
  }

  const host = await mount(<TerminalWithClosedDrawer />)
  const offscreen = host.querySelector<HTMLInputElement>('.offscreen-input')!
  offscreen.getBoundingClientRect = () => ({ left: -300, right: -20, top: 10, bottom: 40, width: 280, height: 30, x: -300, y: 10, toJSON: () => ({}) })
  const drawerSearch = host.querySelector<HTMLInputElement>('.drawer-search')!
  const term = host.querySelector<HTMLElement>('.term-screen')!
  const isOpen = () => !!document.querySelector('.preview-keyboard.open')

  await act(async () => {
    frame.dataset.keyboard = 'show'
    await new Promise(resolve => setTimeout(resolve, 10))
  })
  assert.equal(isOpen(), true)
  assert.equal(frame.dataset.keyboard, 'on')
  assert.notEqual(document.activeElement, drawerSearch)
  assert.notEqual(document.activeElement, offscreen)

  await act(async () => {
    term.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
  })
  assert.equal(isOpen(), false)
  assert.equal(frame.dataset.keyboard, 'off')

  await act(async () => {
    frame.dataset.keyboard = 'show'
    await new Promise(resolve => setTimeout(resolve, 10))
  })
  assert.equal(isOpen(), true)
  await act(async () => {
    desktopArea.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
  })
  assert.equal(isOpen(), false)
  assert.equal(frame.dataset.keyboard, 'off')

  await act(async () => {
    frame.dataset.keyboard = 'show'
    await new Promise(resolve => setTimeout(resolve, 10))
  })
  assert.equal(isOpen(), true)
  let toggles = 0
  kbBtn.addEventListener('click', () => {
    toggles += 1
    frame.dataset.keyboard = frame.dataset.keyboard === 'on' ? 'hide' : 'show'
  })
  await act(async () => {
    kbBtn.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    kbBtn.click()
    await new Promise(resolve => setTimeout(resolve, 10))
  })
  assert.equal(toggles, 1)
  assert.equal(isOpen(), false)
  assert.equal(frame.dataset.keyboard, 'off')
})
