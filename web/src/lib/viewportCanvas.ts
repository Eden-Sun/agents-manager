export const SCREENSHOT_OVERLAY_ATTR = 'data-screenshot-overlay'

function copyStyles() {
  const rules = []
  for (const sheet of document.styleSheets) {
    if (sheet.disabled || (sheet.media?.mediaText && !matchMedia(sheet.media.mediaText).matches)) continue
    try {
      for (const rule of sheet.cssRules) {
        if (rule instanceof CSSMediaRule) {
          if (matchMedia(rule.conditionText).matches) {
            for (const nested of rule.cssRules) rules.push(nested.cssText)
          }
        } else rules.push(rule.cssText)
      }
    } catch {
      continue
    }
  }
  rules.push('*{scrollbar-width:none!important}*,*::before,*::after{animation:none!important;transition:none!important;caret-color:transparent!important}')
  return rules.join('\n')
}

function freezeBox(copy: HTMLElement, rect: DOMRect) {
  copy.style.boxSizing = 'border-box'
  copy.style.width = copy.style.minWidth = copy.style.maxWidth = rect.width + 'px'
  copy.style.height = copy.style.minHeight = copy.style.maxHeight = rect.height + 'px'
  copy.style.flex = 'none'
}

function imageData(source: HTMLImageElement | HTMLCanvasElement) {
  if (source instanceof HTMLCanvasElement) return source.toDataURL()
  if (!source.naturalWidth) return ''
  if (source.currentSrc.startsWith('data:')) return source.currentSrc
  const canvas = document.createElement('canvas')
  const ratio = Math.min(1, 2048 / Math.max(source.naturalWidth, source.naturalHeight))
  canvas.width = Math.max(1, Math.round(source.naturalWidth * ratio))
  canvas.height = Math.max(1, Math.round(source.naturalHeight * ratio))
  canvas.getContext('2d')?.drawImage(source, 0, 0, canvas.width, canvas.height)
  return canvas.toDataURL()
}

const dataUrl = /url\(\s*["']?data:image\//i

function usesImage(style: CSSStyleDeclaration) {
  return [style.backgroundImage, style.maskImage, style.borderImageSource, style.listStyleImage, style.content]
    .some(value => dataUrl.test(value))
}

export function copyViewport(bounds: DOMRect, nav = navigator) {
  const ios = /iPhone|iPad|iPod/.test(nav.userAgent) || (nav.platform === 'MacIntel' && nav.maxTouchPoints > 1)
  const webkit = ios || (/AppleWebKit/.test(nav.userAgent) && !/(Chrome|Chromium)\//.test(nav.userAgent))
  const styles = copyStyles()
  const checkCSS = webkit && dataUrl.test(styles)
  let redraw = false
  const doc = document.implementation.createHTMLDocument()
  function clone(source: Element): Element | null {
    if (source.matches(`script,style,link,[${SCREENSHOT_OVERLAY_ATTR}]`)) return null
    const copy = doc.importNode(source, false)
    if (source instanceof HTMLElement && copy instanceof HTMLElement) {
      if (source.matches('.msg,.sidebar,.shelf')) {
        const r = source.getBoundingClientRect()
        if (r.right <= bounds.left || r.bottom <= bounds.top || r.left >= bounds.right || r.top >= bounds.bottom) {
          freezeBox(copy, r)
          return copy
        }
      }
      if (webkit && !redraw && (checkCSS || dataUrl.test(source.style.cssText))) {
        redraw = usesImage(getComputedStyle(source)) ||
          (checkCSS && ['::before', '::after'].some(pseudo => usesImage(getComputedStyle(source, pseudo))))
      }
      if (source instanceof HTMLIFrameElement) {
        copy.removeAttribute('src')
        copy.removeAttribute('srcdoc')
        return copy
      }
      if (source === document.activeElement && source !== document.body) {
        const style = getComputedStyle(source)
        copy.style.borderColor = style.borderColor
        copy.style.boxShadow = style.boxShadow
        copy.style.outline = style.outline
      }
      if (source instanceof HTMLTextAreaElement) {
        if (source.scrollTop || source.scrollLeft) {
          const field = doc.createElement('div')
          const style = getComputedStyle(source)
          for (const name of style) field.style.setProperty(name, style.getPropertyValue(name))
          const content = doc.createElement('div')
          content.style.translate = `${-source.scrollLeft}px ${-source.scrollTop}px`
          content.textContent = source.value
          field.append(content)
          return field
        }
        copy.textContent = source.value
        return copy
      }
      if (source instanceof HTMLInputElement) {
        if (source.type !== 'file') copy.setAttribute('value', source.type === 'password' ? '•'.repeat(source.value.length) : source.value)
        copy.toggleAttribute('checked', source.checked)
      }
      if (source instanceof HTMLOptionElement) copy.toggleAttribute('selected', source.selected)
      if (source instanceof HTMLImageElement || source instanceof HTMLCanvasElement) {
        copy.removeAttribute('srcset')
        copy.removeAttribute('loading')
        try {
          const data = imageData(source)
          if (webkit && data.startsWith('data:image/')) redraw = true
          if (source instanceof HTMLImageElement) copy.setAttribute('src', data)
          else copy.style.background = 'url(' + data + ') center / 100% 100% no-repeat'
        } catch {
          copy.removeAttribute('src')
          freezeBox(copy, source.getBoundingClientRect())
        }
      }
    }
    const x = source.scrollLeft
    const y = source.scrollTop
    for (const node of source.childNodes) {
      if (node instanceof Element) {
        const child = clone(node)
        if (!child) continue
        if ((x || y) && child instanceof HTMLElement) {
          const position = getComputedStyle(node).position
          if (position === 'static') {
            child.style.position = 'relative'
            child.style.left = -x + 'px'
            child.style.top = -y + 'px'
          } else if (position !== 'fixed' && position !== 'sticky') {
            child.style.translate = `${-x}px ${-y}px`
          }
        }
        copy.append(child)
      } else if (node.nodeType === Node.TEXT_NODE) {
        if (x || y) {
          const span = doc.createElement('span')
          span.style.cssText = `position:relative;left:${-x}px;top:${-y}px`
          span.textContent = node.textContent
          copy.append(span)
        } else copy.append(node.textContent ?? '')
      }
    }
    return copy
  }
  const html = doc.importNode(document.documentElement, false)
  const style = doc.createElement('style')
  style.textContent = styles
  html.append(style, clone(document.body)!)
  return { html, redraw }
}

export async function paintViewport(canvas: HTMLCanvasElement, draw: () => void, redraw: boolean) {
  draw()
  if (!redraw) return
  const sample = document.createElement('canvas')
  sample.width = 64
  sample.height = 96
  const ctx = sample.getContext('2d', { willReadFrequently: true })
  const read = () => {
    ctx?.clearRect(0, 0, sample.width, sample.height)
    ctx?.drawImage(canvas, 0, 0, sample.width, sample.height)
    return ctx?.getImageData(0, 0, sample.width, sample.height).data
  }
  const deadline = performance.now() + 600
  let previous = read()
  for (let retry = 0; retry < 6; retry++) {
    const remaining = deadline - performance.now()
    if (retry > 0 && remaining <= 0) break
    await new Promise(resolve => setTimeout(resolve, Math.min(100, remaining)))
    draw()
    const current = read()
    if (!current || current.every((value, i) => value === previous?.[i])) break
    previous = current
  }
}

export async function renderViewport(background: string) {
  const viewport = window.visualViewport
  const width = window.innerWidth
  const height = window.innerHeight
  const bounds = new DOMRect(viewport?.offsetLeft, viewport?.offsetTop, viewport?.width ?? width, viewport?.height ?? height)
  const scale = Math.min(
    (window.devicePixelRatio || 1) * (viewport?.scale ?? 1),
    3,
    4096 / Math.max(bounds.width, bounds.height),
    Math.sqrt(4_000_000 / (bounds.width * bounds.height)),
  )
  const { html: copy, redraw } = copyViewport(bounds)
  const html = new XMLSerializer().serializeToString(copy)
    .replace(/[^\t\n\r\u0020-\uD7FF\uE000-\uFFFD\u{10000}-\u{10FFFF}]/gu, '')
  const theme = document.documentElement.dataset.theme
  const themeAttr = theme === 'light' || theme === 'dark' ? ` data-theme="${theme}"` : ''
  const svg = `<svg${themeAttr} xmlns="http://www.w3.org/2000/svg" width="${width}" height="${height}"><foreignObject width="100%" height="100%">${html}</foreignObject></svg>`
  const image = new Image()
  image.src = 'data:image/svg+xml;charset=utf-8,' + encodeURIComponent(svg)
  await image.decode()
  const canvas = document.createElement('canvas')
  canvas.width = Math.round(bounds.width * scale)
  canvas.height = Math.round(bounds.height * scale)
  const ctx = canvas.getContext('2d')
  if (!ctx) throw new Error('canvas_2d_unavailable')
  await paintViewport(canvas, () => {
    ctx.resetTransform()
    ctx.clearRect(0, 0, canvas.width, canvas.height)
    ctx.fillStyle = background
    ctx.fillRect(0, 0, canvas.width, canvas.height)
    ctx.scale(scale, scale)
    ctx.drawImage(image, -bounds.x, -bounds.y)
  }, redraw)
  return canvas
}
