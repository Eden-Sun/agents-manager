import { useLayoutEffect, useRef } from 'react'

const BLOCKED_MIN = 80
const TRACK_AND_TWO_LINES = 78

export function phoneKbFit(o: { chat: number; tabs: number; tabsHidden: boolean; others: number; pad: number; box: number; row: number }): { hideTabs: boolean; showRow: boolean; showTrack: boolean } {
  const withTabs = o.chat - (o.tabsHidden ? o.tabs : 0) - o.others
  const base = o.pad + o.box
  const hideTabs = withTabs < base
  const free = (hideTabs ? withTabs + o.tabs : withTabs) - base
  const showRow = free >= o.row
  return { hideTabs, showRow, showTrack: free - (showRow ? o.row : 0) >= TRACK_AND_TWO_LINES }
}

export function usePhoneKbFit(enabled: boolean) {
  const ref = useRef<HTMLDivElement>(null)
  useLayoutEffect(() => {
    const composer = ref.current
    const chat = composer?.closest<HTMLElement>('.chat')
    if (!enabled || !composer || !chat || typeof ResizeObserver === 'undefined') return
    const box = composer.querySelector<HTMLElement>(':scope > .composer-box')
    const row = composer.querySelector<HTMLElement>(':scope > .phone-dock-row')
    if (!box || !row) return
    let tabs = 0
    const reset = () => {
      delete composer.dataset.kbRow
      delete composer.dataset.kbTabs
      delete composer.dataset.kbTrack
    }
    const measure = () => {
      if (document.documentElement.dataset.kbOpen !== '1') return reset()
      const height = (el: Element) => el.getBoundingClientRect().height
      const tabsHidden = composer.dataset.kbTabs === 'off'
      if (!tabsHidden) tabs = height(document.querySelector('.main > .unread-bar-wrap') ?? document.createElement('i'))
      const others = [...chat.children]
        .filter((el) => !el.matches('.msg-list-wrap, .chat-dock') && !['absolute', 'fixed'].includes(getComputedStyle(el).position))
        .reduce((sum, el) => sum + (el.matches('.blocked') ? Math.min(BLOCKED_MIN, el.scrollHeight) : height(el)), 0)
      const style = getComputedStyle(composer)
      const fit = phoneKbFit({
        chat: chat.clientHeight,
        tabs,
        tabsHidden,
        others,
        pad: parseFloat(style.paddingTop) + parseFloat(style.paddingBottom),
        box: height(box),
        row: height(row) && height(row) + parseFloat(getComputedStyle(row).marginTop) + parseFloat(getComputedStyle(row).marginBottom),
      })
      if (fit.hideTabs) composer.dataset.kbTabs = 'off'
      else delete composer.dataset.kbTabs
      if (fit.showRow) delete composer.dataset.kbRow
      else composer.dataset.kbRow = 'off'
      if (fit.showTrack) delete composer.dataset.kbTrack
      else composer.dataset.kbTrack = 'off'
    }
    measure()
    const ro = new ResizeObserver(measure)
    for (const el of [chat, box, row]) ro.observe(el)
    return () => {
      ro.disconnect()
      reset()
    }
  }, [enabled])
  return ref
}
