import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { setupDom, teardownDom } from '../testing/domHarness'
import { copyViewport, paintViewport } from './viewportCanvas'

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
    const { html: copy } = copyViewport(new DOMRect(5, 20, 360, 640))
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
    const { html: copy } = copyViewport(bounds)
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

test('only WebKit retries embedded images, canvas copies and applied CSS images', () => {
  const bounds = new DOMRect(0, 0, 390, 844)
  const capture = (agent: string, touch = false) => copyViewport(bounds, {
    userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 ' + agent,
    platform: touch ? 'MacIntel' : '',
    maxTouchPoints: touch ? 5 : 0,
  } as Navigator).redraw
  const host = document.createElement('section')
  const styles = document.createElement('style')
  const data = 'data:image/png;base64,iVBORw0KGgo='
  styles.textContent = `.unused-thumbnail { background-image: url("${data}") }`
  document.head.append(styles)
  document.body.append(host)
  try {
    assert.equal(capture('Safari/605'), false)
    const img = document.createElement('img')
    Object.defineProperties(img, { naturalWidth: { value: 1 }, currentSrc: { value: data } })
    host.append(img)
    assert.equal(capture('Safari/605'), true)
    assert.equal(capture('Chrome/135 Safari/537'), false)
    assert.equal(capture('iPhone CriOS/135'), true)
    assert.equal(capture('Macintosh Chrome/135', true), true)
    const canvas = document.createElement('canvas')
    canvas.toDataURL = () => data
    host.replaceChildren(canvas)
    assert.equal(capture('Safari/605'), true)
    host.replaceChildren()
    host.className = 'unused-thumbnail'
    assert.equal(capture('Safari/605'), true)
    assert.equal(capture('Chrome/135'), false)
  } finally {
    host.remove()
    styles.remove()
  }
})

test('paint once on the fast path, stop after matching samples and cap changing frames', async () => {
  const canvas = document.createElement('canvas')
  const original = HTMLCanvasElement.prototype.getContext
  let draws = 0
  let stableAt = 1
  const draw = () => { draws++ }
  HTMLCanvasElement.prototype.getContext = (() => ({
    clearRect() {},
    drawImage() {},
    getImageData(_x: number, _y: number, width: number, height: number) {
      assert.ok(width * height <= 64 * 96)
      return { data: new Uint8ClampedArray([Math.min(draws, stableAt)]) }
    },
  })) as unknown as typeof original
  try {
    await paintViewport(canvas, draw, false)
    assert.equal(draws, 1)
    draws = 0
    await paintViewport(canvas, draw, true)
    assert.equal(draws, 2)
    draws = 0
    stableAt = 2
    await paintViewport(canvas, draw, true)
    assert.equal(draws, 3)
    draws = 0
    stableAt = 100
    await paintViewport(canvas, draw, true)
    assert.ok(draws >= 2 && draws <= 7)
  } finally {
    HTMLCanvasElement.prototype.getContext = original
  }
})

test('WebKit copy drops large blurred shadows and turns spread rings into outlines', async () => {
  const { webkitShadowFix } = await import('./viewportCanvas')
  const vars = new Map([['--shadow', '0 1px 2px rgb(27 36 48 / 8%), 0 4px 14px rgb(27 36 48 / 6%)']])
  assert.deepEqual(webkitShadowFix('0 0 0 1.5px var(--accent)', vars), { shadow: 'none', outline: '1.5px solid var(--accent)' })
  assert.deepEqual(webkitShadowFix('var(--shadow)', vars), { shadow: 'none' })
  assert.deepEqual(webkitShadowFix('0 6px 16px rgba(0, 0, 0, 0.28), 0 0 0 2px rgb(10 132 255)', vars), {
    shadow: 'none',
    outline: '2px solid rgb(10 132 255)',
  })
  assert.deepEqual(webkitShadowFix('0 1px 2px rgb(0 0 0 / 8%)', vars), { shadow: 'none' })
  assert.deepEqual(webkitShadowFix('2px 3px 0 rgb(0 0 0 / 30%)', vars), { shadow: '2px 3px 0 rgb(0 0 0 / 30%)' })
  assert.deepEqual(webkitShadowFix('inset 0 0 0 1px var(--ring)', vars), { shadow: 'inset 0 0 0 1px var(--ring)' })
  assert.deepEqual(webkitShadowFix('none', vars), { shadow: 'none' })
  assert.deepEqual(webkitShadowFix('rgb(0 0 0 / 40%) 0px 6px 18px 0px', vars), { shadow: 'none' })
})

test('the copied stylesheet carries the shadow fix only for WebKit agents', () => {
  const bounds = new DOMRect(0, 0, 390, 844)
  const styles = document.createElement('style')
  styles.textContent = [
    ':root{--shadow: 0 4px 14px rgb(0 0 0 / 20%)}',
    '.wk-tab{box-shadow: var(--shadow)}',
    '.wk-chip{box-shadow: 0 0 0 1.5px var(--accent)}',
    '.wk-mixed{box-shadow: 0 6px 16px rgba(0, 0, 0, 0.28), 0 0 0 2px rgb(10 132 255)}',
  ].join('\n')
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-tab">t</div>'
  document.body.append(host)
  const nav = (ua: string) => ({ userAgent: ua, platform: '', maxTouchPoints: 0 } as Navigator)
  try {
    const webkitCss = copyViewport(bounds, nav('Mozilla/5.0 AppleWebKit/605.1.15 Safari/605')).html.querySelector('style')!.textContent!
    assert.match(webkitCss, /\.wk-tab \{[^}]*box-shadow: none/)
    assert.match(webkitCss, /\.wk-chip \{[^}]*outline: 1\.5px solid var\(--accent\)/)
    assert.match(webkitCss, /\.wk-mixed \{[^}]*outline: 2px solid rgb\(10 132 255\)/)
    assert.ok(!webkitCss.includes('0 4px 14px rgb(0 0 0 / 20%);}'), 'blurred shadow declaration rewritten, definition may remain')
    const chromeCss = copyViewport(bounds, nav('Mozilla/5.0 AppleWebKit/537.36 Chrome/135 Safari/537.36')).html.querySelector('style')!.textContent!
    assert.match(chromeCss, /\.wk-tab \{[^}]*box-shadow: var\(--shadow\)/)
    assert.match(chromeCss, /\.wk-chip \{[^}]*box-shadow: 0 0 0 1\.5px var\(--accent\)/)
    assert.ok(!chromeCss.includes('outline: 1.5px solid var(--accent)'), 'Chromium copy keeps the ring as box-shadow')
  } finally {
    host.remove()
    styles.remove()
  }
})

test('WebKit vars resolve for the current theme, own outlines win over ring conversion', () => {
  const bounds = new DOMRect(0, 0, 390, 844)
  const styles = document.createElement('style')
  styles.textContent = [
    ':root{--wk-s: 0 0 0 2px rgb(255 0 0)}',
    '[data-theme="dark"]{--wk-s: 0 4px 14px rgb(0 0 0 / 40%)}',
    '.wk-var{box-shadow: var(--wk-s)}',
    '.wk-own{outline: 3px dashed rgb(0 0 255); box-shadow: 0 0 0 2px rgb(255 0 0)}',
    '.wk-none{box-shadow: none !important}',
    '.wk-last{color: red; box-shadow: 0 0 0 2px rgb(255 0 0)}',
  ].join('\n')
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-own" style="outline: 3px dashed rgb(0 0 255); box-shadow: 0 0 0 2px rgb(255 0 0)">x</div>'
  document.body.append(host)
  const nav = (ua: string) => ({ userAgent: ua, platform: '', maxTouchPoints: 0 } as Navigator)
  const webkit = nav('Mozilla/5.0 AppleWebKit/605.1.15 Safari/605')
  try {
    delete document.documentElement.dataset.theme
    const lightCss = copyViewport(bounds, webkit).html.querySelector('style')!.textContent!
    assert.match(lightCss, /\.wk-var \{[^}]*outline: 2px solid rgb\(255 0 0\)/, 'light var ring becomes outline')
    document.documentElement.dataset.theme = 'dark'
    const darkCss = copyViewport(bounds, webkit).html.querySelector('style')!.textContent!
    assert.match(darkCss, /\.wk-var \{[^}]*box-shadow: none/, 'dark var blurred shadow dropped')
    assert.ok(!/\.wk-var \{[^}]*outline/.test(darkCss), 'light ring not used under dark theme')
    assert.match(darkCss, /\.wk-own \{[^}]*outline-style: dashed/, 'own outline kept')
    assert.ok(!/\.wk-own \{[^}]*outline: 2px solid/.test(darkCss), 'ring does not replace own outline in the same rule')
    assert.match(darkCss, /\.wk-none \{[^}]*box-shadow: none\s*!important/)
    assert.match(darkCss, /\.wk-last \{[^}]*outline: 2px solid rgb\(255 0 0\)/, 'last declaration still converted')
    const copy = copyViewport(bounds, webkit).html
    const own = copy.querySelector('.wk-own')! as HTMLElement
    assert.equal(own.style.boxShadow, 'none', 'inline ring shadow dropped')
    assert.match(own.style.outline, /dashed/, 'inline own outline kept over ring outline')
  } finally {
    delete document.documentElement.dataset.theme
    host.remove()
    styles.remove()
  }
})

test('the copy keeps the pinned bottom gap with live safe areas in rules, variables and inline styles', () => {
  const sheet = document.createElement('style')
  sheet.textContent = `
    :root { --edge: env(safe-area-inset-left, calc(2px + var(--other))); }
    .test-dock { --padding: max(6px, env(safe-area-inset-bottom, 0px)); }
    .test-shelf { height: calc(44px + env(safe-area-inset-bottom)); }
  `
  const host = document.createElement('section')
  host.innerHTML = '<div style="--top:env(safe-area-inset-top);--right:env(safe-area-inset-right, 1px)"><article style="position:static">last</article></div>'
  document.head.append(sheet)
  document.body.append(host)
  const original = globalThis.getComputedStyle
  try {
    for (const bottom of [0, 34]) {
      globalThis.getComputedStyle = (element, pseudo) => element.parentNode === document.body && element !== host
        ? { paddingTop: '3px', paddingRight: '4px', paddingBottom: bottom + 'px', paddingLeft: '5px' } as CSSStyleDeclaration
        : original(element, pseudo)
      const list = host.firstElementChild!
      const liveHeight = 812 - 44 - bottom - Math.max(6, bottom)
      list.scrollTop = 1200 + 24 - liveHeight
      const before = document.body.innerHTML
      const { html } = copyViewport(new DOMRect(0, 0, 402, 812))
      assert.equal(document.body.innerHTML, before)
      const css = html.querySelector('style')!.textContent!
      assert.match(css, /--edge:\s*5px\s*;/)
      const inline = html.querySelector('section > div')!.getAttribute('style')!
      assert.match(inline, /--top:\s*3px/)
      assert.match(inline, /--right:\s*4px/)
      const dock = Number(/max\(6px,\s*(\d+)px\)/.exec(css)![1])
      const shelf = Number(/calc\(44px \+ (\d+)px\)/.exec(css)![1])
      const lastBottom = 1200 + parseFloat(html.querySelector('article')!.style.top)
      assert.equal(812 - 44 - shelf - Math.max(6, dock) - lastBottom, 24)
    }
  } finally {
    globalThis.getComputedStyle = original
    host.remove()
    sheet.remove()
  }
})
