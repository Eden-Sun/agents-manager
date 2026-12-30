import { useCallback, useSyncExternalStore } from 'react'

export const DRAWER_QUERY = '(max-width: 1024px)'

export const PHONE_QUERY = '(max-width: 640px)'

export const PHONE_LANDSCAPE_QUERY = '(max-height: 500px) and (min-width: 500px) and (max-width: 1000px) and (pointer: coarse)'

export const PHONE_CHAT_QUERY = `${PHONE_QUERY}, ${PHONE_LANDSCAPE_QUERY}`

export const TABLET_QUERY = '(min-width: 641px) and (max-width: 1366px)'

export const DESKTOP_POINTER_QUERY = '(min-width: 721px) and (pointer: fine)'

export const VIEWPORT_PIN_QUERY = '(max-width: 1366px)'

export function usePhoneChat(): boolean {
  const narrow = useMediaQuery(PHONE_QUERY)
  const landscape = useMediaQuery(PHONE_LANDSCAPE_QUERY)
  return narrow || landscape
}

export function usePhonePage(): boolean {
  const narrow = useMediaQuery(PHONE_QUERY)
  const drawer = useMediaQuery(DRAWER_QUERY)
  const coarse = useMediaQuery('(pointer: coarse)')
  return narrow || (coarse && drawer)
}

export function usePhonePortrait(): boolean {
  const narrow = useMediaQuery(PHONE_QUERY)
  const landscape = useMediaQuery(PHONE_LANDSCAPE_QUERY)
  return narrow && !landscape
}

export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (onChange: () => void) => {
      const mq = window.matchMedia(query)
      mq.addEventListener('change', onChange)
      return () => mq.removeEventListener('change', onChange)
    },
    [query],
  )
  const snapshot = useCallback(() => window.matchMedia(query).matches, [query])
  return useSyncExternalStore(
    subscribe,
    snapshot,
    () => false,
  )
}
