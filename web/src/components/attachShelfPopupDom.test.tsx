import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { act, mount, setupDom, teardownDom, unmountAll, until } from '../testing/domHarness'
import { AttachPicker } from './Attachments'
import { useShelf } from '../store/shelf'

let realMatchMedia: typeof window.matchMedia

function installMatchMedia(width: number) {
  window.matchMedia = ((query: string) => {
    const maxM = query.match(/max-width:\s*(\d+)px/)
    const minM = query.match(/min-width:\s*(\d+)px/)
    const matches = (maxM ? width <= Number(maxM[1]) : true) && (minM ? width >= Number(minM[1]) : true)
    return {
      matches,
      media: query,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent() {
        return false
      },
    } as MediaQueryList
  }) as typeof window.matchMedia
}

before(async () => {
  await setupDom()
  realMatchMedia = window.matchMedia
})

afterEach(async () => {
  await unmountAll()
  delete document.documentElement.dataset.kbOpen
  useShelf.getState().clear()
})

after(async () => {
  window.matchMedia = realMatchMedia
  await teardownDom()
})

test('phone with keyboard open and shelf items: shows badge, opens popup keeping focus, inserts item, dismisses on outside tap and Esc', async () => {
  installMatchMedia(390)
  document.documentElement.dataset.kbOpen = '1'
  const img = new File([new Uint8Array([1, 2, 3])], 'shot.png', { type: 'image/png' })
  const log = new File(['hello'], 'notes.txt', { type: 'text/plain' })
  useShelf.getState().add([img, log])

  const picked: File[] = []
  await mount(
    <div className="composer-box">
      <textarea aria-label="msg" />
      <AttachPicker onFiles={(fs) => picked.push(...fs)} />
    </div>,
  )

  const textarea = document.querySelector<HTMLTextAreaElement>('textarea')!
  textarea.focus()
  assert.equal(document.activeElement, textarea)

  const btn = document.querySelector<HTMLButtonElement>('.attach-pick')!
  const badge = btn.querySelector('.attach-shelf-badge')
  assert.ok(badge)
  assert.equal(badge.textContent, '2')
  assert.equal(btn.getAttribute('aria-haspopup'), 'menu')
  assert.equal(btn.getAttribute('aria-expanded'), 'false')

  const pd = new Event('pointerdown', { bubbles: true, cancelable: true })
  btn.dispatchEvent(pd)
  assert.equal(pd.defaultPrevented, true, 'pointerdown prevents default so keyboard stays open')
  assert.equal(document.activeElement, textarea)

  await act(async () => btn.click())
  const pop = document.querySelector('.attach-shelf-pop')
  assert.ok(pop, 'popup opens above composer')
  assert.equal(btn.getAttribute('aria-expanded'), 'true')
  const rows = pop.querySelectorAll('.attach-shelf-item')
  assert.equal(rows.length, 2)
  assert.ok(pop.querySelector('.attach-shelf-thumb'))
  assert.ok(pop.querySelector('.attach-shelf-file'))
  assert.ok(pop.querySelector('.attach-shelf-pick'))

  await act(async () => {
    window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
  })
  assert.equal(document.querySelector('.attach-shelf-pop'), null, 'Escape closes popup')

  await act(async () => btn.click())
  assert.ok(document.querySelector('.attach-shelf-pop'))
  await act(async () => {
    document.body.dispatchEvent(new Event('pointerdown', { bubbles: true, cancelable: true }))
  })
  assert.equal(document.querySelector('.attach-shelf-pop'), null, 'outside tap closes popup')

  await act(async () => btn.click())
  const firstItem = document.querySelector<HTMLButtonElement>('.attach-shelf-item')!
  const itemPd = new Event('pointerdown', { bubbles: true, cancelable: true })
  firstItem.dispatchEvent(itemPd)
  assert.equal(itemPd.defaultPrevented, true)
  await act(async () => firstItem.click())
  assert.equal(picked.length, 1)
  assert.equal(picked[0].name, 'shot.png')
  assert.equal(useShelf.getState().handed.length, 1)
  assert.equal(document.querySelector('.attach-shelf-pop'), null)
  assert.equal(document.activeElement, textarea)
})

test('phone with keyboard open: removing last shelf item closes popup and hides badge', async () => {
  installMatchMedia(390)
  document.documentElement.dataset.kbOpen = '1'
  useShelf.getState().add([new File(['a'], 'only.txt', { type: 'text/plain' })])

  await mount(<AttachPicker onFiles={() => {}} />)
  const btn = document.querySelector<HTMLButtonElement>('.attach-pick')!
  await act(async () => btn.click())
  assert.ok(document.querySelector('.attach-shelf-pop'))

  const rm = document.querySelector<HTMLButtonElement>('.attach-shelf-x')!
  await act(async () => rm.click())
  await until(() => document.querySelector('.attach-shelf-pop') === null, 'popup closes when shelf empties')
  assert.equal(btn.querySelector('.attach-shelf-badge'), null)
  assert.equal(btn.getAttribute('aria-haspopup'), null)
})

test('no badge or popup when shelf empty, keyboard closed, or on desktop', async () => {
  installMatchMedia(390)
  document.documentElement.dataset.kbOpen = '1'
  await mount(<AttachPicker onFiles={() => {}} />)
  assert.equal(document.querySelector('.attach-shelf-badge'), null)

  await unmountAll()
  delete document.documentElement.dataset.kbOpen
  useShelf.getState().add([new File(['a'], 'a.txt', { type: 'text/plain' })])
  await mount(<AttachPicker onFiles={() => {}} />)
  assert.equal(document.querySelector('.attach-shelf-badge'), null)

  await unmountAll()
  installMatchMedia(1280)
  document.documentElement.dataset.kbOpen = '1'
  await mount(<AttachPicker onFiles={() => {}} />)
  assert.equal(document.querySelector('.attach-shelf-badge'), null)
})
