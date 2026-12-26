import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { setupDom, teardownDom } from '../testing/domHarness'
import { copyViewport } from './viewportCanvas'

before(async () => { await setupDom() })
after(teardownDom)

test('offscreen boxes retain both dimensions and visible content survives nested scroll offsets', () => {
  const host = document.createElement('section')
  host.innerHTML = `
    <aside class="sidebar">hidden</aside>
    <main>
      <article class="msg">earlier</article>
      <article class="msg" style="position:static"><pre><code style="position:static">visible</code></pre></article>
      <article class="msg">later</article>
      <div style="position:fixed">menu</div>
      <header style="position:sticky">sticky</header>
    </main>
    <aside class="shelf">right</aside>
    <div data-screenshot-overlay>busy</div>`
  document.body.append(host)
  try {
    const [sidebar, old, current, later, shelf] = host.querySelectorAll<HTMLElement>('aside,article')
    sidebar.getBoundingClientRect = () => new DOMRect(-295, 0, 300, 800)
    old.getBoundingClientRect = () => new DOMRect(5, -100, 280, 120)
    current.getBoundingClientRect = () => new DOMRect(5, 20, 350, 100)
    later.getBoundingClientRect = () => new DOMRect(5, 660, 300, 80)
    shelf.getBoundingClientRect = () => new DOMRect(365, 20, 270, 600)
    host.querySelector('main')!.scrollTop = 146
    host.querySelector('pre')!.scrollLeft = 75
    const before = host.outerHTML
    const copy = copyViewport(new DOMRect(5, 20, 360, 640))
    assert.equal(copy.querySelector('aside')!.textContent, '')
    assert.equal(copy.querySelector('aside')!.style.width, '300px')
    assert.equal(copy.querySelector('article')!.style.height, '120px')
    assert.equal(copy.querySelector('article')!.textContent, '')
    assert.equal(copy.querySelector('article:last-of-type')!.textContent, '')
    assert.equal(copy.querySelector('.shelf')!.textContent, '')
    const code = copy.querySelector('code')!
    assert.equal(code.textContent, 'visible')
    assert.equal(code.closest('article')!.style.top, '-146px')
    assert.equal(code.style.left, '-75px')
    assert.equal(copy.querySelector('main div')!.getAttribute('style'), 'position:fixed')
    assert.equal(copy.querySelector('header')!.style.top, '')
    assert.equal(copy.querySelector('[data-screenshot-overlay]'), null)
    assert.equal(host.outerHTML, before)
    assert.equal(host.querySelector('main')!.scrollTop, 146)
  } finally {
    host.remove()
  }
})

test('portal controls reflect current values and failure leaves the page alone', () => {
  const portal = document.createElement('section')
  portal.innerHTML = '<textarea>old</textarea><input type="checkbox"><select><option>A</option><option>B</option></select><div class="msg">end</div>'
  document.body.append(portal)
  try {
    portal.querySelector('textarea')!.value = 'new & <text>'
    portal.querySelector('input')!.checked = true
    portal.querySelector('select')!.selectedIndex = 1
    const bounds = new DOMRect(0, 0, 390, 844)
    const copy = copyViewport(bounds)
    assert.equal(copy.querySelector('textarea')!.textContent, 'new & <text>')
    assert.equal(copy.querySelector('input')!.hasAttribute('checked'), true)
    assert.equal(copy.querySelector('option[selected]')!.textContent, 'B')
    const before = portal.outerHTML
    portal.querySelector('.msg')!.getBoundingClientRect = () => { throw new Error('measurement failed') }
    assert.throws(() => copyViewport(bounds), /measurement failed/)
    assert.equal(portal.outerHTML, before)
    assert.equal(portal.querySelector('textarea')!.value, 'new & <text>')
  } finally {
    portal.remove()
  }
})
