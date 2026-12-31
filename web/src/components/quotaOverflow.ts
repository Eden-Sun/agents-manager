import { useLayoutEffect, useState, type RefObject } from 'react'

export const QUOTA_MORE_PX = 40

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

function fit(wrap: HTMLElement, open: HTMLElement): number {
  const more = open.querySelector<HTMLElement>(':scope > .quota-more')
  const cells = [...open.querySelectorAll<HTMLElement>(':scope > .quota-hp')]
  for (const c of cells) c.removeAttribute('data-overflow')
  let available = budget(wrap, open)
  for (const el of open.children) {
    if (el !== more && !el.classList.contains('quota-hp')) available -= outerWidth(el as HTMLElement)
  }
  const hidden = hiddenCells(cells.map(outerWidth), available, QUOTA_MORE_PX, cells.findIndex((c) => c.matches('.focused, [data-focused]')))
  cells.forEach((c, i) => c.toggleAttribute('data-overflow', hidden[i]))
  return hidden.filter(Boolean).length
}

export function useQuotaOverflow(wrap: RefObject<HTMLElement | null>, enabled: boolean): number {
  const [count, setCount] = useState(0)
  useLayoutEffect(() => {
    const strip = wrap.current
    const open = strip?.querySelector<HTMLElement>('.quota-open')
    if (!strip || !open) return
    if (!enabled) {
      for (const c of open.querySelectorAll('[data-overflow]')) c.removeAttribute('data-overflow')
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
    content?.observe(strip, { subtree: true, childList: true, characterData: true })
    const size = typeof ResizeObserver === 'undefined' ? null : new ResizeObserver(again)
    size?.observe(strip)
    for (const el of inFlowSiblings(strip, open)) size?.observe(el)
    for (const child of open.children) if (!child.classList.contains('quota-more')) size?.observe(child)
    return () => {
      live = false
      content?.disconnect()
      size?.disconnect()
    }
  })
  return count
}
