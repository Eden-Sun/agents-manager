import { useCallback, useEffect, useRef } from 'react'
import { VIEWPORT_PIN_QUERY, useMediaQuery } from './useMediaQuery'

export const SHEET_SELECTOR = '.modal, .bot-settings, .confirm-dialog'

export function revealInSheet(active: Pick<Element, 'closest' | 'scrollIntoView'> | null | undefined): boolean {
  if (!active || typeof active.closest !== 'function' || !active.closest(SHEET_SELECTOR)) return false
  active.scrollIntoView({ block: 'nearest' })
  return true
}

export function useViewportPin() {
  const keyboardHeight = useRef(0)
  const update = useRef<() => void>(null)
  const narrow = useMediaQuery(VIEWPORT_PIN_QUERY)
  useEffect(() => {
    if (!narrow) return
    const viewport = window.visualViewport
    const root = document.documentElement
    const apply = () => {
      const vv = keyboardHeight.current ? { height: window.innerHeight - keyboardHeight.current, offsetTop: 0 } : viewport
      if (vv) {
        root.style.setProperty('--vvh', `${Math.round(vv.height)}px`)
        root.style.setProperty('--vvt', `${Math.round(vv.offsetTop)}px`)
      } else {
        root.style.removeProperty('--vvh')
        root.style.removeProperty('--vvt')
      }
      if (vv && vv.height < window.innerHeight - 100) root.dataset.kbOpen = '1'
      else delete root.dataset.kbOpen
      if (window.scrollY !== 0 || window.scrollX !== 0) window.scrollTo(0, 0)
      if (root.scrollTop !== 0) root.scrollTop = 0
    }
    update.current = apply
    apply()
    let timers: ReturnType<typeof setTimeout>[] = []
    const cancelTimers = () => timers.forEach(timer => clearTimeout(timer))
    const onFocus = () => {
      cancelTimers()
      timers = [setTimeout(apply, 50), setTimeout(apply, 250), setTimeout(() => {
        apply()
        revealInSheet(document.activeElement)
      }, 600)]
    }
    viewport?.addEventListener('resize', apply)
    viewport?.addEventListener('scroll', apply)
    window.addEventListener('focusin', onFocus)
    window.addEventListener('focusout', onFocus)
    return () => {
      cancelTimers()
      update.current = null
      viewport?.removeEventListener('resize', apply)
      viewport?.removeEventListener('scroll', apply)
      window.removeEventListener('focusin', onFocus)
      window.removeEventListener('focusout', onFocus)
      root.style.removeProperty('--vvh')
      root.style.removeProperty('--vvt')
      delete root.dataset.kbOpen
    }
  }, [narrow])
  return useCallback((height: number) => {
    keyboardHeight.current = height
    update.current?.()
  }, [])
}
