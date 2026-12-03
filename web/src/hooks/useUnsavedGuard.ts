import { useEffect } from 'react'

let active = 0

export function unsavedGuardActive(): boolean {
  return active > 0
}

export function useUnsavedGuard(dirty: boolean): void {
  useEffect(() => {
    if (!dirty) return
    const onBeforeUnload = (e: BeforeUnloadEvent) => {
      e.preventDefault()
      e.returnValue = ''
    }
    active += 1
    window.addEventListener('beforeunload', onBeforeUnload)
    return () => {
      active -= 1
      window.removeEventListener('beforeunload', onBeforeUnload)
    }
  }, [dirty])
}
