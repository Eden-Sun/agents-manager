import { useSyncExternalStore } from 'react'
import { useT } from '../lib/i18n'
import { dismissedStaleBundle, subscribeStaleBundle } from '../lib/staleBundle'
import './staleBundleMenuItem.css'

export function StaleBundleMenuItem({ onReload = () => window.location.reload() }: { onReload?: () => void }) {
  const t = useT()
  const dismissed = useSyncExternalStore(subscribeStaleBundle, dismissedStaleBundle, dismissedStaleBundle)
  if (dismissed === null) return null
  return (
    <button type="button" className="stale-bundle-menu-item" onClick={() => onReload()}>
      <span className="stale-bundle-menu-item-text">{t('AG Man 有新版本')}</span>
      <span className="stale-bundle-menu-item-pill">↻ {t('重新整理')}</span>
    </button>
  )
}
