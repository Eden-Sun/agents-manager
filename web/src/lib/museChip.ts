import { useEffect, useState } from 'react'
import { fetchMuseApiSettings, type MuseApiSettings } from '../api/museApi'

let cached: MuseApiSettings | null | undefined
let inflight: Promise<MuseApiSettings | null> | null = null
const listeners = new Set<(s: MuseApiSettings) => void>()

export function publishMuseApiSettings(s: MuseApiSettings): void {
  cached = s
  for (const listen of listeners) listen(s)
}

export function resetMuseApiSettingsForTest(): void {
  cached = undefined
  inflight = null
}

function loadSettings(): Promise<MuseApiSettings | null> {
  if (cached !== undefined) return Promise.resolve(cached)
  inflight ??= fetchMuseApiSettings()
    .then((s) => {
      cached = s
      return s
    })
    .catch(() => {
      cached = null
      return null
    })
    .finally(() => {
      inflight = null
    })
  return inflight
}

export function useMuseApiSettings(): MuseApiSettings | null {
  const [settings, setSettings] = useState<MuseApiSettings | null>(cached ?? null)
  useEffect(() => {
    let alive = true
    listeners.add(setSettings)
    void loadSettings().then((s) => {
      if (alive) setSettings(s)
    })
    return () => {
      alive = false
      listeners.delete(setSettings)
    }
  }, [])
  return settings
}

export function museChipVisible(settings: MuseApiSettings | null, variant: 'chip' | 'cell' | 'row' = 'chip'): boolean {
  if (!settings?.enabled) return false
  if (variant !== 'row' && settings.hide_quota_chip) return false
  if (!settings.auto_stop) return true
  const at = Date.parse(settings.stop_at)
  return !Number.isNaN(at)
}
