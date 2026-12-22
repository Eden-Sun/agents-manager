import { create } from 'zustand'
import { fetchTurboSettings, type TurboSettings } from '../api/turboMode'
import { ApiError } from '../api/types'

interface TurboModeState {
  settings: TurboSettings | null
}

export const useTurboMode = create<TurboModeState>(() => ({ settings: null }))

export function useTurboOn(): boolean {
  return useTurboMode((s) => s.settings?.enabled === true)
}

let generation = 0
let inflight: Promise<TurboSettings> | null = null

export function publishTurboMode(settings: TurboSettings | null): void {
  generation += 1
  inflight = null
  useTurboMode.setState({ settings })
}

export function loadTurboMode(): Promise<TurboSettings> {
  if (inflight) return inflight
  const mine = generation
  const p = fetchTurboSettings().then(
    (settings) => {
      if (mine === generation) publishTurboMode(settings)
      return settings
    },
    (e: unknown) => {
      if (mine === generation && e instanceof ApiError && (e.status === 403 || e.status === 404)) publishTurboMode(null)
      else if (inflight === p) inflight = null
      throw e
    },
  )
  inflight = p
  return p
}
