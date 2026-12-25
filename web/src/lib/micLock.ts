import { create } from 'zustand'

export type MicOwner = 'call' | 'input' | 'conversation'

interface MicLockState {
  owner: MicOwner | null
}

export const useMicLock = create<MicLockState>(() => ({ owner: null }))

let releaseCurrent: (() => void) | null = null

export function acquireMic(owner: MicOwner, onRelease: () => void): boolean {
  const cur = useMicLock.getState().owner
  if (cur === 'call' && owner !== 'call') return false
  if (cur && cur !== owner) {
    const prev = releaseCurrent
    releaseCurrent = null
    useMicLock.setState({ owner: null })
    prev?.()
  }
  releaseCurrent = onRelease
  useMicLock.setState({ owner })
  return true
}

export function releaseMic(owner: MicOwner): void {
  if (useMicLock.getState().owner !== owner) return
  releaseCurrent = null
  useMicLock.setState({ owner: null })
}

export function resetMicLockForTest(): void {
  releaseCurrent = null
  useMicLock.setState({ owner: null })
}
