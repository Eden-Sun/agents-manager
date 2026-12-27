export const SCREENSHOT_OVERLAY_ATTR = 'data-screenshot-overlay'

function splitShadowList(value: string): string[] {
  const parts: string[] = []
  let depth = 0
  let cur = ''
  for (const ch of value) {
    if (ch === '(') depth++
    else if (ch === ')') depth = Math.max(0, depth - 1)
    if (ch === ',' && depth === 0) {
      parts.push(cur)
      cur = ''
    } else {
      cur += ch
    }
  }
  if (cur.trim()) parts.push(cur)
  return parts
}

function shadowTokens(part: string): string[] {
  const tokens: string[] = []
  let depth = 0
  let cur = ''
  for (const ch of part.trim()) {
    if (ch === '(') depth++
    else if (ch === ')') depth = Math.max(0, depth - 1)
    if (/\s/.test(ch) && depth === 0) {
      if (cur) {
        tokens.push(cur)
        cur = ''
      }
    } else {
      cur += ch
    }
  }
  if (cur) tokens.push(cur)
  return tokens
}

const shadowLength = /^-?(?:\d+\.?\d*|\.\d+)(?:[a-z%]+)?$/i

export function webkitShadowFix(value: string, options: { hasOutline?: boolean; rounded?: boolean } = {}): { shadow: string; outline?: string } {
  const trimmed = value.trim()
  if (!trimmed || trimmed === 'none') return { shadow: 'none' }
  const kept: string[] = []
  let outline: string | undefined
  for (const part of splitShadowList(trimmed)) {
    const tokens = shadowTokens(part)
    if (!tokens.length) continue
    const inset = tokens.includes('inset')
    const lens = tokens.filter((t) => shadowLength.test(t))
    const color = tokens.filter((t) => !shadowLength.test(t) && t !== 'inset').join(' ')
    const zero = (t: string | undefined) => t !== undefined && parseFloat(t) === 0
    if (!inset && lens.length >= 3 && !zero(lens[2])) continue
    if (!inset && lens.length >= 4 && zero(lens[0]) && zero(lens[1]) && zero(lens[2]) && Number.parseFloat(lens[3]) > 0) {
      if (!options.hasOutline && !options.rounded && !outline) {
        outline = `${lens[3]} solid ${color || 'currentColor'}`
        continue
      }
    }
    kept.push(part.trim())
  }
  return { shadow: kept.length ? kept.join(', ') : 'none', ...(outline ? { outline } : {}) }
}

function readSafeArea() {
  const probe = document.createElement('div')
  probe.style.cssText = 'position:fixed;visibility:hidden;pointer-events:none;padding:env(safe-area-inset-top) env(safe-area-inset-right) env(safe-area-inset-bottom) env(safe-area-inset-left)'
  document.body.append(probe)
  try {
    const style = getComputedStyle(probe)
    return { top: style.paddingTop, right: style.paddingRight, bottom: style.paddingBottom, left: style.paddingLeft }
  } finally {
    probe.remove()
  }
}

function resolveSafeArea(text: string, insets: ReturnType<typeof readSafeArea>) {
  const start = /\benv\(\s*safe-area-inset-(top|right|bottom|left)\s*(?=[,)])/gi
  let result = ''
  let from = 0
  for (let match; (match = start.exec(text));) {
    let depth = 1
    while (depth && start.lastIndex < text.length) {
      const ch = text[start.lastIndex++]
      if (ch === '(') depth++
      if (ch === ')') depth--
    }
    if (depth) break
    result += text.slice(from, match.index) + insets[match[1].toLowerCase() as keyof typeof insets]
    from = start.lastIndex
  }
  return result + text.slice(from)
}

function copyStyles(webkit: boolean) {
  const rules: string[] = []
  const shadowElements = new Set<Element>()
  const focusWithinShadowElements = new Set<Element>()
  const shadowPseudos = new Map<Element, Set<'before' | 'after'>>()
  function addShadowTargets(selector: string) {
    const pseudos = [...selector.matchAll(/::?(before|after)\b/gi)].map(match => match[1].toLowerCase() as 'before' | 'after')
    const target = selector.replace(/::?(?:before|after)\b/gi, '')
    if (!target.trim() || (!pseudos.length && target.includes('::'))) return
    try {
      if (/:focus-within\b/i.test(selector)) {
        const focusWithinTarget = target.replace(/:focus-within\b/gi, '')
        const active = document.activeElement
        if (active) {
          for (const element of document.querySelectorAll(focusWithinTarget)) {
            if (element !== active && element.contains(active)) focusWithinShadowElements.add(element)
          }
        }
        return
      }
      for (const element of document.querySelectorAll(target)) {
        if (!pseudos.length) {
          shadowElements.add(element)
          continue
        }
        let selected = shadowPseudos.get(element)
        if (!selected) {
          selected = new Set()
          shadowPseudos.set(element, selected)
        }
        for (const pseudo of pseudos) selected.add(pseudo)
      }
    } catch {
      return
    }
  }
  function scanShadowRules(source: CSSRuleList) {
    for (const rule of source) {
      if (rule instanceof CSSStyleRule && rule.style.getPropertyValue('box-shadow')) addShadowTargets(rule.selectorText)
      if ('cssRules' in rule) scanShadowRules((rule as CSSGroupingRule).cssRules)
    }
  }
  for (const sheet of document.styleSheets) {
    if (sheet.disabled || (sheet.media?.mediaText && !matchMedia(sheet.media.mediaText).matches)) continue
    try {
      if (webkit) scanShadowRules(sheet.cssRules)
      for (const rule of sheet.cssRules) {
        if (rule instanceof CSSMediaRule) {
          if (matchMedia(rule.conditionText).matches) {
            for (const nested of rule.cssRules) {
              rules.push(nested.cssText)
            }
          }
        } else {
          rules.push(rule.cssText)
        }
      }
    } catch {
      continue
    }
  }
  rules.push('*{scrollbar-width:none!important}*,*::before,*::after{animation:none!important;transition:none!important;caret-color:transparent!important}')
  return { css: rules.join('\n'), shadowElements, focusWithinShadowElements, shadowPseudos }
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
  const iosVersion = /CPU(?: iPhone)? OS (\d+)[_.](\d+)/i.exec(nav.userAgent)
  const roundedOutlinesWork = iosVersion && (Number(iosVersion[1]) > 16 || (Number(iosVersion[1]) === 16 && Number(iosVersion[2]) >= 4))
  const preserveRoundedRings = ios && !roundedOutlinesWork
  const webkit = ios || (/AppleWebKit/.test(nav.userAgent) && !/(Chrome|Chromium)\//.test(nav.userAgent))
  const { css: styles, shadowElements, focusWithinShadowElements, shadowPseudos } = copyStyles(webkit)
  const insets = readSafeArea()
  const checkCSS = webkit && dataUrl.test(styles)
  let redraw = false
  const pseudoShadowRules: string[] = []
  let nextPseudoShadowId = 0
  let pseudoSpecificityId = 'vpc-shadow-specificity'
  while (document.getElementById(pseudoSpecificityId)) pseudoSpecificityId += '-'
  const doc = document.implementation.createHTMLDocument()
  function clone(source: Element): Element | null {
    if (source.matches(`script,style,link,[${SCREENSHOT_OVERLAY_ATTR}]`)) return null
    const copy = doc.importNode(source, false)
    if (source instanceof HTMLElement && copy instanceof HTMLElement) {
      const shadowStyle = webkit && (shadowElements.has(source) || focusWithinShadowElements.has(source) || source.style.boxShadow) ? getComputedStyle(source) : undefined
      if (shadowStyle) {
        if (focusWithinShadowElements.has(source) && source !== document.activeElement) {
          copy.style.setProperty('box-shadow', 'none', 'important')
        } else {
          const rounded = preserveRoundedRings && [shadowStyle.borderTopLeftRadius, shadowStyle.borderTopRightRadius, shadowStyle.borderBottomRightRadius, shadowStyle.borderBottomLeftRadius]
            .some(radius => radius !== '' && radius !== '0px')
          const hasOutline = shadowStyle.outlineStyle !== '' && shadowStyle.outlineStyle !== 'none'
          const fixed = webkitShadowFix(shadowStyle.boxShadow, { hasOutline, rounded })
          copy.style.setProperty('box-shadow', fixed.shadow, 'important')
          if (fixed.outline) {
            copy.style.setProperty('outline', fixed.outline, 'important')
            copy.style.setProperty('outline-offset', '0px', 'important')
          }
        }
      }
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
      const pseudoTargets = webkit ? shadowPseudos.get(source) : undefined
      if (pseudoTargets) {
        let id: string | undefined
        for (const pseudo of pseudoTargets) {
          const pseudoStyle = getComputedStyle(source, `::${pseudo}`)
          if (pseudoStyle.boxShadow === 'none') continue
          const rounded = preserveRoundedRings && [pseudoStyle.borderTopLeftRadius, pseudoStyle.borderTopRightRadius, pseudoStyle.borderBottomRightRadius, pseudoStyle.borderBottomLeftRadius]
            .some(radius => radius !== '' && radius !== '0px')
          const hasOutline = pseudoStyle.outlineStyle !== '' && pseudoStyle.outlineStyle !== 'none'
          const fixed = webkitShadowFix(pseudoStyle.boxShadow, { hasOutline, rounded })
          if (fixed.shadow === pseudoStyle.boxShadow && !fixed.outline) continue
          if (!id) {
            do {
              id = `vpc-shadow-${nextPseudoShadowId++}`
            } while (document.getElementById(id))
            copy.setAttribute('data-vpc-shadow-copy', id)
          }
          const outline = fixed.outline ? `outline:${fixed.outline}!important;outline-offset:0px!important;` : ''
          pseudoShadowRules.push(`[data-vpc-shadow-copy="${id}"]:not(#${pseudoSpecificityId}):not(#${pseudoSpecificityId}):not(#${pseudoSpecificityId})::${pseudo}{box-shadow:${fixed.shadow}!important;${outline}}`)
        }
      }
      if (source === document.activeElement && source !== document.body) {
        const style = shadowStyle ?? getComputedStyle(source)
        copy.style.borderColor = style.borderColor
        if (webkit) {
          if (!shadowStyle) copy.style.setProperty('box-shadow', style.boxShadow, 'important')
          if (style.outlineStyle !== '' && style.outlineStyle !== 'none') {
            copy.style.setProperty('outline', style.outline, 'important')
          }
        } else {
          copy.style.boxShadow = style.boxShadow
          copy.style.outline = style.outline
        }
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
  const body = clone(document.body)!
  const style = doc.createElement('style')
  style.textContent = resolveSafeArea(styles, insets) + (pseudoShadowRules.length ? '\n' + pseudoShadowRules.join('\n') : '')
  html.append(style, body)
  for (const element of [html, ...html.querySelectorAll('[style]')]) {
    const value = element.getAttribute('style')
    if (value && /safe-area-inset-/i.test(value)) element.setAttribute('style', resolveSafeArea(value, insets))
  }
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
