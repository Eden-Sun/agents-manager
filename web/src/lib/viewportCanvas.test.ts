import assert from 'node:assert/strict'
import test, { after, before } from 'node:test'
import { setupDom, teardownDom } from '../testing/domHarness'
import { copyViewport, paintViewport } from './viewportCanvas'

type ShadowStyleOverride = Partial<Record<'boxShadow' | 'borderColor' | 'outline' | 'outlineOffset' | 'outlineStyle' | 'borderTopLeftRadius' | 'borderTopRightRadius' | 'borderBottomRightRadius' | 'borderBottomLeftRadius', string>>

function withComputedStyleOverrides(overrides: Map<Element, ShadowStyleOverride>, run: () => void) {
  const original = window.getComputedStyle
  window.getComputedStyle = ((element: Element, pseudo?: string | null) => {
    const style = original.call(window, element, pseudo)
    const values = overrides.get(element)
    if (!values) return style
    return new Proxy(style, {
      get(target, property) {
        if (typeof property === 'string' && property in values) return values[property as keyof ShadowStyleOverride]
        return Reflect.get(target, property, target)
      },
    })
  }) as typeof window.getComputedStyle
  try {
    run()
  } finally {
    window.getComputedStyle = original
  }
}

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

test('WebKit shadow parser keeps a later ring after converting the first ring', async () => {
  const { webkitShadowFix } = await import('./viewportCanvas')
  assert.deepEqual(webkitShadowFix('0px 0px 0px 1.5px rgb(255, 0, 0)'), {
    shadow: 'none',
    outline: '1.5px solid rgb(255, 0, 0)',
  })
  assert.deepEqual(webkitShadowFix('0px 0px 0px 1px rgb(255, 0, 0), 0px 0px 0px 3px rgb(0, 0, 255)'), {
    shadow: '0px 0px 0px 3px rgb(0, 0, 255)',
    outline: '1px solid rgb(255, 0, 0)',
  })
  assert.deepEqual(webkitShadowFix('0px 0px 0px 2px rgb(255, 0, 0)'), {
    shadow: 'none',
    outline: '2px solid rgb(255, 0, 0)',
  })
  assert.deepEqual(webkitShadowFix('0px 1px 2px rgb(0, 0, 0)'), { shadow: 'none' })
  assert.deepEqual(webkitShadowFix('2px 3px 0px rgb(0, 0, 0)'), { shadow: '2px 3px 0px rgb(0, 0, 0)' })
  assert.deepEqual(webkitShadowFix('inset 0px 0px 0px 1px rgb(0, 0, 0)'), { shadow: 'inset 0px 0px 0px 1px rgb(0, 0, 0)' })
  assert.deepEqual(webkitShadowFix('none'), { shadow: 'none' })
  assert.deepEqual(webkitShadowFix('0px 0px 0px 2px rgb(255, 0, 0)', { hasOutline: true }), {
    shadow: '0px 0px 0px 2px rgb(255, 0, 0)',
  })
})

test('WebKit copy uses the computed value for each theme and selector scope', () => {
  const bounds = new DOMRect(0, 0, 390, 844)
  const styles = document.createElement('style')
  styles.textContent = [
    ':root:not([data-theme="light"]){--wk-theme-ring: 0 0 0 2px rgb(0, 0, 255)}',
    '@media (prefers-color-scheme: dark){:root:not([data-theme="light"]){--wk-theme-ring: 0 0 0 3px rgb(0, 0, 255)}}',
    '.wk-theme{box-shadow:var(--wk-theme-ring)}',
    ':root{--wk-scope-ring:0 0 0 1px rgb(0, 0, 255)}',
    '.wk-local{--wk-scope-ring:0 0 0 3px rgb(255, 0, 0);box-shadow:var(--wk-scope-ring)}',
    '.wk-global{box-shadow:var(--wk-scope-ring)}',
  ].join('\n')
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-theme">t</div><div class="wk-local">l</div><div class="wk-global">g</div>'
  const nav = (ua: string) => ({ userAgent: ua, platform: '', maxTouchPoints: 0 } as Navigator)
  document.body.append(host)
  const theme = host.querySelector('.wk-theme')!
  const local = host.querySelector('.wk-local')!
  const global = host.querySelector('.wk-global')!
  const overrides = new Map<Element, ShadowStyleOverride>([
    [theme, { boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 1px' }],
    [local, { boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 3px' }],
    [global, { boxShadow: 'rgb(0, 0, 255) 0px 0px 0px 1px' }],
  ])
  try {
    document.documentElement.dataset.theme = 'light'
    withComputedStyleOverrides(overrides, () => {
      const light = copyViewport(bounds, nav('Mozilla/5.0 AppleWebKit/605.1.15 Safari/605')).html
      assert.match((light.querySelector('.wk-theme') as HTMLElement).style.outline, /rgb\(255, 0, 0\) solid 1px/)
      assert.match((light.querySelector('.wk-local') as HTMLElement).style.outline, /rgb\(255, 0, 0\) solid 3px/)
      assert.match((light.querySelector('.wk-global') as HTMLElement).style.outline, /rgb\(0, 0, 255\) solid 1px/)
      document.documentElement.dataset.theme = 'dark'
      overrides.set(theme, { boxShadow: 'rgb(0, 0, 255) 0px 0px 0px 2px' })
      const dark = copyViewport(bounds, nav('Mozilla/5.0 AppleWebKit/605.1.15 Safari/605')).html
      assert.match((dark.querySelector('.wk-theme') as HTMLElement).style.outline, /rgb\(0, 0, 255\) solid 2px/)
    })
  } finally {
    delete document.documentElement.dataset.theme
    host.remove()
    styles.remove()
  }
})

test('WebKit copy uses resolved variables, calculations, and fallbacks from computed styles', () => {
  const bounds = new DOMRect(0, 0, 390, 844)
  const styles = document.createElement('style')
  styles.textContent = [
    ':root{--wk-a:var(--wk-b,calc(1px + 1px))}',
    '.wk-value{box-shadow:var(--wk-a,0 0 0 4px rgb(0, 255, 0)),0 1px 4px rgb(0, 0, 0)}',
  ].join('\n')
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-value">x</div>'
  document.body.append(host)
  const nav = (ua: string) => ({ userAgent: ua, platform: '', maxTouchPoints: 0 } as Navigator)
  const value = host.querySelector('.wk-value')!
  try {
    withComputedStyleOverrides(new Map([[value, { boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 2px, rgb(0, 0, 0) 0px 1px 4px' }]]), () => {
      const copy = copyViewport(bounds, nav('Mozilla/5.0 AppleWebKit/605.1.15 Safari/605')).html
      assert.match((copy.querySelector('.wk-value') as HTMLElement).style.outline, /rgb\(255, 0, 0\) solid 2px/)
      assert.equal((copy.querySelector('.wk-value') as HTMLElement).style.boxShadow, 'none')
    })
  } finally {
    host.remove()
    styles.remove()
  }
})

test('WebKit copy does not revive a shadow canceled by a later declaration', () => {
  const styles = document.createElement('style')
  styles.textContent = '.wk-cancel{box-shadow:0 0 0 2px rgb(255, 0, 0)}.wk-cancel{box-shadow:none}'
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-cancel">x</div>'
  document.body.append(host)
  try {
    const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator)
    assert.doesNotMatch(copy.html.querySelector('style')!.textContent!, /\.wk-cancel\s*\{[^}]*outline:/)
    assert.equal((copy.html.querySelector('.wk-cancel') as HTMLElement).style.outline, '')
  } finally {
    host.remove()
    styles.remove()
  }
})

test('WebKit copy retains rings alongside explicit outlines in grouping rules', () => {
  const styles = document.createElement('style')
  styles.textContent = [
    '@supports (display: grid){.wk-support{outline:3px dashed blue;box-shadow:0 0 0 2px red}}',
    '@layer shadow{.wk-layer{outline:3px dashed blue;box-shadow:0 0 0 2px red}}',
    '@container (min-width: 1px){.wk-container{outline:3px dashed blue;box-shadow:0 0 0 2px red}}',
  ].join('\n')
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = [
    '<div class="wk-support" style="box-shadow:0 0 0 2px red">s</div>',
    '<div class="wk-layer" style="box-shadow:0 0 0 2px red">l</div>',
    '<div class="wk-container" style="box-shadow:0 0 0 2px red">c</div>',
  ].join('')
  document.body.append(host)
  const overrides = new Map<Element, ShadowStyleOverride>([...host.children].map((element): [Element, ShadowStyleOverride] => [element, {
    boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 2px',
    outlineStyle: 'dashed',
  }]))
  try {
    withComputedStyleOverrides(overrides, () => {
      const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator).html
      for (const name of ['support', 'layer', 'container']) {
        const element = copy.querySelector(`.wk-${name}`) as HTMLElement
        assert.notEqual(element.style.boxShadow, 'none', `${name} ring remains available`)
        assert.equal(element.style.outline, '', `${name} authored outline is not replaced`)
      }
    })
  } finally {
    host.remove()
    styles.remove()
  }
})

test('custom properties ending in box-shadow keep their name and value', () => {
  const styles = document.createElement('style')
  styles.textContent = ':root{--widget-box-shadow:0 0 0 2px red}.wk-custom{box-shadow:var(--widget-box-shadow)}'
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-custom">x</div>'
  document.body.append(host)
  const element = host.querySelector('.wk-custom')!
  try {
    withComputedStyleOverrides(new Map([[element, { boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 2px' }]]), () => {
      const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator)
      assert.match(copy.html.querySelector('style')!.textContent!, /--widget-box-shadow:\s*0 0 0 2px red/)
      assert.match((copy.html.querySelector('.wk-custom') as HTMLElement).style.outline, /rgb\(255, 0, 0\) solid 2px/)
    })
  } finally {
    host.remove()
    styles.remove()
  }
})

test('rounded iOS rings remain shadows so older outlines cannot square the corners', () => {
  const styles = document.createElement('style')
  styles.textContent = '.wk-dot{border-radius:50%;box-shadow:0 0 0 2px red}'
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-dot">x</div>'
  document.body.append(host)
  const dot = host.querySelector('.wk-dot')!
  try {
    withComputedStyleOverrides(new Map([[dot, {
      boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 2px',
      borderTopLeftRadius: '50%',
      borderTopRightRadius: '50%',
      borderBottomRightRadius: '50%',
      borderBottomLeftRadius: '50%',
    }]]), () => {
      const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 15_7 like Mac OS X) AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator).html
      const copiedDot = copy.querySelector('.wk-dot') as HTMLElement
      assert.equal(copiedDot.style.outline, '')
      assert.match(copiedDot.style.boxShadow, /0px 0px 0px 2px/)
      const newer = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 16_4 like Mac OS X) AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator).html
      const newerDot = newer.querySelector('.wk-dot') as HTMLElement
      assert.match(newerDot.style.outline, /rgb\(255, 0, 0\) solid 2px/)
      assert.equal(newerDot.style.boxShadow, 'none')
    })
  } finally {
    host.remove()
    styles.remove()
  }
})

test('WebKit pseudo-element rings use computed shadow values', () => {
  const styles = document.createElement('style')
  styles.textContent = '.wk-pseudo::before{content:"";box-shadow:0 0 0 2px red}'
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-pseudo">x</div>'
  document.body.append(host)
  const element = host.querySelector('.wk-pseudo')!
  try {
    withComputedStyleOverrides(new Map([[element, { boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 2px' }]]), () => {
      const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator).html
      const target = copy.querySelector('.wk-pseudo')!
      const id = target.getAttribute('data-vpc-shadow-copy')
      assert.ok(id)
      assert.match(copy.querySelector('style')!.textContent!, new RegExp(`\\[data-vpc-shadow-copy="${id}"\\].*::before\\{box-shadow:none!important;outline:2px solid rgb\\(255, 0, 0\\)!important;`))
    })
  } finally {
    host.remove()
    styles.remove()
  }
})

test('Chromium copy leaves shadow styles unchanged', () => {
  const styles = document.createElement('style')
  styles.textContent = '.wk-chrome{box-shadow:0 0 0 2px red}'
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-chrome">x</div>'
  document.body.append(host)
  try {
    const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/537.36 Chrome/135 Safari/537.36', platform: '', maxTouchPoints: 0 } as Navigator).html
    assert.match(copy.querySelector('style')!.textContent!, /\.wk-chrome\s*\{[^}]*box-shadow:/)
    assert.equal((copy.querySelector('.wk-chrome') as HTMLElement).style.boxShadow, '')
  } finally {
    host.remove()
    styles.remove()
  }
})

test('WebKit copy preserves focused focus-visible outlines with and without shadows', () => {
  const styles = document.createElement('style')
  styles.textContent = [
    '.wk-focus:focus-visible{outline:3px dashed rgb(0, 0, 255);outline-offset:2px}',
    '.wk-focus-shadow:focus-visible{outline:3px dashed rgb(0, 0, 255);outline-offset:2px;box-shadow:0 0 0 2px rgb(255, 0, 0)}',
  ].join('\n')
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<input class="wk-focus"><input class="wk-focus-shadow">'
  document.body.append(host)
  const focus = host.querySelector('.wk-focus') as HTMLInputElement
  const focusShadow = host.querySelector('.wk-focus-shadow') as HTMLInputElement
  const overrides = new Map<Element, ShadowStyleOverride>([
    [focus, { boxShadow: 'none', outline: 'rgb(0, 0, 255) dashed 3px', outlineOffset: '2px', outlineStyle: 'dashed' }],
    [focusShadow, { boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 2px', outline: 'rgb(0, 0, 255) dashed 3px', outlineOffset: '2px', outlineStyle: 'dashed' }],
  ])
  try {
    for (const [source, selector] of [[focus, '.wk-focus'], [focusShadow, '.wk-focus-shadow']] as const) {
      source.focus()
      withComputedStyleOverrides(overrides, () => {
        const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator).html
        const copied = copy.querySelector(selector) as HTMLElement
        assert.match(copied.style.outline, /rgb\(0, 0, 255\) dashed 3px/)
        if (source === focusShadow) assert.match(copied.style.boxShadow, /0px 0px 0px 2px/)
      })
    }
  } finally {
    host.remove()
    styles.remove()
  }
})

test('WebKit copy freezes shadows before freezing offscreen boxes', () => {
  const styles = document.createElement('style')
  styles.textContent = '.sidebar{box-shadow:0 4px 14px rgb(0, 0, 0 / 20%)}'
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<aside class="sidebar"></aside>'
  document.body.append(host)
  const sidebar = host.querySelector('.sidebar')!
  sidebar.getBoundingClientRect = () => new DOMRect(-312, 0, 312, 844)
  try {
    withComputedStyleOverrides(new Map([[sidebar, { boxShadow: 'rgba(0, 0, 0, 0.2) 0px 4px 14px 0px' }]]), () => {
      const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator).html
      assert.equal((copy.querySelector('.sidebar') as HTMLElement).style.boxShadow, 'none')
    })
  } finally {
    host.remove()
    styles.remove()
  }
})

test('WebKit copy freezes computed focus-within shadows with their other shadow layers', () => {
  const styles = document.createElement('style')
  styles.textContent = '.wk-focus-parent:focus-within{box-shadow:0 0 0 2px red,inset 0 1px 0 rgb(0 0 0 / 20%)}'
  document.head.append(styles)
  const host = document.createElement('section')
  host.innerHTML = '<div class="wk-focus-parent"><input></div>'
  document.body.append(host)
  const parent = host.querySelector('.wk-focus-parent')!
  host.querySelector('input')!.focus()
  const querySelectorAll = document.querySelectorAll
  document.querySelectorAll = ((selector: string) => selector === '.wk-focus-parent:focus-within'
    ? [parent] as unknown as NodeListOf<Element>
    : querySelectorAll.call(document, selector)) as typeof document.querySelectorAll
  try {
    withComputedStyleOverrides(new Map([[parent, { boxShadow: 'rgb(255, 0, 0) 0px 0px 0px 2px, inset 0px 1px 0px 0px rgba(0, 0, 0, 0.2)', borderColor: 'rgb(47, 111, 228)' }]]), () => {
      const copy = copyViewport(new DOMRect(0, 0, 390, 844), { userAgent: 'Mozilla/5.0 AppleWebKit/605.1.15 Safari/605', platform: '', maxTouchPoints: 0 } as Navigator).html
      assert.equal((copy.querySelector('.wk-focus-parent') as HTMLElement).style.borderColor, 'rgb(47, 111, 228)')
      assert.match((copy.querySelector('.wk-focus-parent') as HTMLElement).style.boxShadow, /inset 0px 1px 0px 0px rgba\(0, 0, 0, 0.2\)/)
      assert.match((copy.querySelector('.wk-focus-parent') as HTMLElement).style.outline, /rgb\(255, 0, 0\) solid 2px/)
    })
  } finally {
    document.querySelectorAll = querySelectorAll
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
