import { useLayoutEffect, useState, type RefObject } from 'react'

export const QUOTA_MORE_PX = 40
export const QUOTA_MODEL_MIN_PX = 48

export function hiddenCells(widths: number[], available: number, more: number = QUOTA_MORE_PX, keep = -1): boolean[] {
  const hidden = widths.map(() => false)
  if (available <= 0 || widths.reduce((sum, w) => sum + w, 0) <= available) return hidden
  let budget = available - more
  const kept = keep >= 0 && widths[keep] <= budget ? keep : -1
  if (kept >= 0) budget -= widths[kept]
  widths.forEach((w, i) => {
    if (i === kept) return
    if (w > budget) hidden[i] = true
    else budget -= w
  })
  return hidden
}

const px = (v: string) => Number.parseFloat(v) || 0

function outerWidth(el: HTMLElement): number {
  const s = getComputedStyle(el)
  const width = el.getBoundingClientRect().width || el.offsetWidth
  return width ? width + px(s.marginLeft) + px(s.marginRight) : 0
}

function inFlowSiblings(wrap: HTMLElement, open: HTMLElement): HTMLElement[] {
  return ([...wrap.children] as HTMLElement[]).filter((el) => {
    if (el === open) return false
    const { position } = getComputedStyle(el)
    return position !== 'absolute' && position !== 'fixed'
  })
}

function budget(wrap: HTMLElement, open: HTMLElement): number {
  const w = getComputedStyle(wrap)
  const s = getComputedStyle(open)
  const siblings = inFlowSiblings(wrap, open)
  return siblings.reduce(
    (left, el) => left - outerWidth(el) - px(w.columnGap),
    wrap.clientWidth - px(w.paddingLeft) - px(w.paddingRight) - px(s.marginLeft) - px(s.marginRight) - px(s.paddingLeft) - px(s.paddingRight) - px(s.borderLeftWidth) - px(s.borderRightWidth) - 1,
  )
}

const count = (hidden: boolean[]) => hidden.filter(Boolean).length

const boxWidth = (el: HTMLElement) => el.getBoundingClientRect().width || el.offsetWidth

const titleOf = (strip: HTMLElement) => strip.parentElement?.querySelector<HTMLElement>(':scope > .main-title') ?? null

function release(title: HTMLElement | null) {
  title?.style.removeProperty('width')
  title?.removeAttribute('data-squeezed')
}

function titleFloor(title: HTMLElement, sub: HTMLElement): number {
  sub.style.display = 'none'
  const name = boxWidth(title)
  sub.style.removeProperty('display')
  const badges = [...sub.querySelectorAll<HTMLElement>(':scope > :is(.blocked-badge, .turn-error-badge, .kind-tag)')]
  const gap = px(getComputedStyle(sub).columnGap)
  const model = sub.querySelector<HTMLElement>(':scope > .model-tag')
  const kept = [...badges.map(outerWidth), model ? Math.min(QUOTA_MODEL_MIN_PX, outerWidth(model)) : 0].filter(Boolean)
  const fixed = kept.reduce((sum, w) => sum + w + gap, -gap)
  return Math.max(name, fixed + px(getComputedStyle(title).paddingLeft))
}

function spare(wrap: HTMLElement, open: HTMLElement): number {
  let available = budget(wrap, open)
  for (const el of open.children) {
    if (!el.matches('.quota-more, .quota-hp')) available -= outerWidth(el as HTMLElement)
  }
  return available
}

function reclaimable(title: HTMLElement, sub: HTMLElement, wrap: HTMLElement): number {
  const spareTitle = boxWidth(title) - titleFloor(title, sub)
  const max = getComputedStyle(wrap).maxWidth
  const headroom = max.endsWith('px') ? px(max) - (boxWidth(wrap) || wrap.clientWidth) : Infinity
  return Math.floor(Math.min(spareTitle, headroom))
}

function squeezeTitle(title: HTMLElement, wrap: HTMLElement, open: HTMLElement, fits: (available: number) => boolean[], widths: number[], hidden: boolean[]): boolean[] {
  const sub = title.querySelector<HTMLElement>(':scope > .main-title-sub')
  if (!sub) return hidden
  const full = boxWidth(title)
  const give = reclaimable(title, sub, wrap)
  const available = spare(wrap, open)
  let best = hidden
  let bestGive = 0
  for (let g = 1; g <= give; g++) {
    const next = fits(available + g)
    if (count(next) < count(best)) {
      best = next
      bestGive = g
    }
  }
  if (!bestGive) return hidden
  const used = widths.reduce((sum, w, i) => sum + (best[i] ? 0 : w), best.includes(true) ? QUOTA_MORE_PX : 0)
  title.style.width = `${full - Math.min(bestGive, Math.ceil(used - available))}px`
  title.setAttribute('data-squeezed', '')
  const actual = fits(spare(wrap, open))
  if (count(actual) < count(hidden)) return actual
  release(title)
  return hidden
}

function fit(wrap: HTMLElement, open: HTMLElement): number {
  const title = titleOf(wrap)
  release(title)
  const cells = [...open.querySelectorAll<HTMLElement>(':scope > .quota-hp')]
  for (const c of cells) c.removeAttribute('data-overflow')
  const widths = cells.map(outerWidth)
  const keep = cells.findIndex((c) => c.matches('.focused, [data-focused]'))
  const fits = (available: number) => hiddenCells(widths, wrap.clientWidth > 0 ? Math.max(available, 1) : available, QUOTA_MORE_PX, keep)
  let hidden = fits(spare(wrap, open))
  if (title && hidden.includes(true)) hidden = squeezeTitle(title, wrap, open, fits, widths, hidden)
  cells.forEach((c, i) => c.toggleAttribute('data-overflow', hidden[i]))
  return count(hidden)
}

export function useQuotaOverflow(wrap: RefObject<HTMLElement | null>, enabled: boolean): number {
  const [count, setCount] = useState(0)
  useLayoutEffect(() => {
    const strip = wrap.current
    const open = strip?.querySelector<HTMLElement>('.quota-open')
    if (!strip || !open) return
    if (!enabled) {
      for (const c of open.querySelectorAll('[data-overflow]')) c.removeAttribute('data-overflow')
      release(titleOf(strip))
      setCount(0)
      return
    }
    const run = () => setCount(fit(strip, open))
    run()
    let live = true
    const again = () => {
      if (live) run()
    }
    void document.fonts?.ready.then(again)
    const content = typeof MutationObserver === 'undefined' ? null : new MutationObserver(again)
    const title = titleOf(strip)
    for (const el of [strip, title]) if (el) content?.observe(el, { subtree: true, childList: true, characterData: true })
    let frame = 0
    const resized = title
      ? () => {
          cancelAnimationFrame(frame)
          frame = requestAnimationFrame(again)
        }
      : again
    const size = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(resized)
    size?.observe(strip)
    for (const el of inFlowSiblings(strip, open)) size?.observe(el)
    for (const child of open.children) if (!child.classList.contains('quota-more')) size?.observe(child)
    return () => {
      live = false
      if (title) cancelAnimationFrame(frame)
      content?.disconnect()
      size?.disconnect()
      release(title)
    }
  })
  return count
}
