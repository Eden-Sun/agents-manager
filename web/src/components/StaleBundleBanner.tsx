import { useEffect, useSyncExternalStore } from 'react'
import { useT } from '../lib/i18n'
import { announceStaleBundle, checkServedBundle, dismissStaleBundle, loadedMainScript, shownStaleBundle, subscribeStaleBundle } from '../lib/staleBundle'
import { useStore } from '../store/store'
import './staleBundleBanner.css'

const LOADED = typeof document === 'undefined' ? null : loadedMainScript(document)

export function StaleBundleBanner({ loaded = LOADED }: { loaded?: string | null } = {}) {
  const t = useT()
  const socket = useStore((s) => s.socket)
  const stale = useSyncExternalStore(subscribeStaleBundle, shownStaleBundle, shownStaleBundle)

  useEffect(() => {
    if (socket !== 'open') return
    let alive = true
    void checkServedBundle(loaded).then((s) => {
      if (alive && s) announceStaleBundle(s)
    })
    return () => {
      alive = false
    }
  }, [socket, loaded])

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState !== 'visible') return
      void checkServedBundle(loaded).then((s) => {
        if (s) announceStaleBundle(s)
      })
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [loaded])

  if (!stale) return null
  return (
    <div className="stale-bundle-banner" role="alert">
      <span className="stale-bundle-text">{t('AG Man 已更新，請重新整理頁面')}</span>
      <button type="button" className="stale-bundle-reload" onClick={() => window.location.reload()}>
        {t('重新整理')}
      </button>
      <button
        type="button"
        className="stale-bundle-dismiss"
        aria-label={t('收起')}
        onClick={() => dismissStaleBundle(stale)}
      >
        ×
      </button>
    </div>
  )
}
