import { useEffect, useSyncExternalStore } from 'react'
import { rawTransport } from '../api'
import { fetchDeployWhatsNew, mockWhatsNewMode, type DeployWhatsNew } from '../api/whatsNew'
import { AUTO_REASK_DELAY_MS, useWhatsNew } from '../hooks/useWhatsNew'
import { useLang, useT, type Lang } from '../lib/i18n'
import {
  announceStaleBundle,
  checkServedBundle,
  dismissStaleBundle,
  loadedBuildSha,
  loadedMainScript,
  shownStaleBundle,
  subscribeStaleBundle,
} from '../lib/staleBundle'
import { useStore } from '../store/store'
import { WhatsNewList } from './WhatsNewList'
import './staleBundleBanner.css'

const LOADED = typeof document === 'undefined' ? null : loadedMainScript(document)
const LOADED_SHA = typeof document === 'undefined' ? null : loadedBuildSha(document)

export interface StaleBundleBannerProps {
  loaded?: string | null
  loadedSha?: string | null
  fetchWhatsNew?: (from: string | null, lang: Lang, opts?: { retry?: boolean }) => Promise<DeployWhatsNew | null>
  autoRetryDelayMs?: number
}

export function StaleBundleBanner({
  loaded = LOADED,
  loadedSha = LOADED_SHA,
  fetchWhatsNew = fetchDeployWhatsNew,
  autoRetryDelayMs = AUTO_REASK_DELAY_MS,
}: StaleBundleBannerProps = {}) {
  const t = useT()
  const lang = useLang()
  const socket = useStore((s) => s.socket)
  const stale = useSyncExternalStore(subscribeStaleBundle, shownStaleBundle, shownStaleBundle)

  useEffect(() => {
    if (rawTransport.mock && mockWhatsNewMode() !== null) {
      announceStaleBundle('/assets/index-MOCK-NEW.js')
    }
  }, [])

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

  const wn = useWhatsNew({
    enabled: Boolean(stale),
    from: loadedSha,
    lang,
    scopeKey: stale,
    fetchWhatsNew,
    autoRetryDelayMs,
  })

  if (!stale) return null

  return (
    <div className="stale-bundle-banner">
      <div className="stale-bundle-head">
        <span className="stale-bundle-text" role="alert">
          {t('AG Man 已更新，請重新整理頁面')}
        </span>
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
      <div className="stale-bundle-whats-new" aria-live="polite">
        <WhatsNewList
          items={wn.data?.items ?? []}
          more={wn.data?.more ?? 0}
          expanded={wn.expanded}
          onToggleExpand={wn.toggleExpanded}
          showTranslate={wn.showTranslate}
          translateBusy={wn.translateBusy}
          translateDisabled={wn.translateDisabled}
          translateLabel={wn.translateLabel}
          onTranslate={wn.onTranslate}
        />
      </div>
    </div>
  )
}
