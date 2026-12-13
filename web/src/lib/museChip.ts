import { useEffect, useState } from 'react'
import { fetchMuseApiSettings, type MuseApiSettings } from '../api/museApi'

let cached: MuseApiSettings | null | undefined
let inflight: Promise<MuseApiSettings | null> | null = null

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
    void loadSettings().then((s) => {
      if (alive) setSettings(s)
    })
    return () => {
      alive = false
    }
  }, [])
  return settings
}

export function museChipVisible(settings: MuseApiSettings | null): boolean {
  if (!settings?.enabled || !settings.auto_stop) return false
  const at = Date.parse(settings.stop_at)
  return !Number.isNaN(at)
}
