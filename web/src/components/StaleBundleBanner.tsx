import { useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { rawTransport } from '../api'
import { fetchDeployWhatsNew, mockWhatsNewMode, type DeployWhatsNew, type WhatsNewRetryRefused } from '../api/whatsNew'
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
import './staleBundleBanner.css'

const LOADED = typeof document === 'undefined' ? null : loadedMainScript(document)
const LOADED_SHA = typeof document === 'undefined' ? null : loadedBuildSha(document)
const PHONE_QUERY = '(max-width: 640px)'
const PHONE_COLLAPSED_LIMIT = 2
const DESKTOP_COLLAPSED_LIMIT = 3
const AUTO_REASK_DELAY_MS = 10_000

function getPhoneSnapshot(): boolean {
  return typeof window !== 'undefined' && typeof window.matchMedia === 'function' ? window.matchMedia(PHONE_QUERY).matches : false
}

function subscribePhone(listener: () => void): () => void {
  if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return () => {}
  const mq = window.matchMedia(PHONE_QUERY)
  mq.addEventListener('change', listener)
  return () => mq.removeEventListener('change', listener)
}

function useIsPhone(): boolean {
  return useSyncExternalStore(subscribePhone, getPhoneSnapshot, () => false)
}

type TranslateState = {
  key: string
  status: 'busy' | 'failed' | 'refused'
  refused?: WhatsNewRetryRefused
}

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
  const isPhone = useIsPhone()
  const [loadedWhatsNew, setLoadedWhatsNew] = useState<{ key: string; data: DeployWhatsNew } | null>(null)
  const [expandedKey, setExpandedKey] = useState<string | null>(null)
  const [translateState, setTranslateState] = useState<TranslateState | null>(null)
  const autoReaskedKeyRef = useRef<string | null>(null)

  const fetchKey = stale ? `${stale}|${loadedSha ?? ''}|${lang}` : null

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

  useEffect(() => {
    if (!fetchKey) return
    let alive = true
    void fetchWhatsNew(loadedSha, lang).then((res) => {
      if (alive && res && res.items.length > 0) setLoadedWhatsNew({ key: fetchKey, data: res })
    })
    return () => {
      alive = false
    }
  }, [fetchKey, loadedSha, lang, fetchWhatsNew])

  const whatsNew = loadedWhatsNew && loadedWhatsNew.key === fetchKey ? loadedWhatsNew.data : null

  const permanentRefusal = whatsNew?.retryRefused === 'attempts_cap' || whatsNew?.retryRefused === 'disabled'

  useEffect(() => {
    if (!fetchKey || whatsNew?.source !== 'fallback' || permanentRefusal) return
    if (autoReaskedKeyRef.current === fetchKey) return
    let alive = true
    const id = setTimeout(() => {
      autoReaskedKeyRef.current = fetchKey
      void fetchWhatsNew(loadedSha, lang).then((res) => {
        if (!alive || !res || res.items.length === 0) return
        setLoadedWhatsNew({ key: fetchKey, data: res })
        if (res.source === 'summary') {
          setTranslateState((cur) => (cur?.key === fetchKey ? null : cur))
        }
      })
    }, autoRetryDelayMs)
    return () => {
      alive = false
      clearTimeout(id)
    }
  }, [fetchKey, loadedSha, lang, fetchWhatsNew, whatsNew?.source, permanentRefusal, autoRetryDelayMs])

  if (!stale) return null

  const expanded = expandedKey === fetchKey
  const items = whatsNew?.items ?? []
  const more = whatsNew?.more ?? 0
  const limit = isPhone ? PHONE_COLLAPSED_LIMIT : DESKTOP_COLLAPSED_LIMIT
  const collapsible = items.length > limit
  const collapsed = collapsible && !expanded
  const visibleItems = collapsed ? items.slice(0, limit) : items
  const hiddenCount = collapsed ? items.length - limit + more : 0
  const activeTranslate = translateState && translateState.key === fetchKey ? translateState : null
  const showTranslate = whatsNew?.source === 'fallback' && lang !== 'en'

  const refusedText = (why: WhatsNewRetryRefused | undefined) => {
    if (why === 'attempts_cap') return t('已達翻譯上限')
    if (why === 'disabled') return t('翻譯功能未開啟')
    return t('翻譯次數已達上限，請稍後再試')
  }

  const onTranslate = () => {
    if (!fetchKey || activeTranslate?.status === 'busy') return
    setTranslateState({ key: fetchKey, status: 'busy' })
    void fetchWhatsNew(loadedSha, lang, { retry: true }).then((res) => {
      if (res && res.items.length > 0) {
        setLoadedWhatsNew({ key: fetchKey, data: res })
      }
      if (res && res.source === 'summary' && res.items.length > 0) {
        setTranslateState(null)
        return
      }
      if (res?.retryRefused) {
        setTranslateState({ key: fetchKey, status: 'refused', refused: res.retryRefused })
        return
      }
      setTranslateState({ key: fetchKey, status: 'failed' })
    })
  }

  const translateBusy = activeTranslate?.status === 'busy'
  const translateRefused = activeTranslate?.status === 'refused' ? activeTranslate.refused : whatsNew?.retryRefused
  const translateDisabled = translateBusy || translateRefused === 'attempts_cap' || translateRefused === 'disabled'
  const translateLabel = translateBusy
    ? t('翻譯中…')
    : translateRefused
      ? refusedText(translateRefused)
      : activeTranslate?.status === 'failed'
        ? t('翻譯失敗，再試一次')
        : t('翻譯')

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
        {visibleItems.length > 0 && (
          <ul className="stale-bundle-list">
            {visibleItems.map((line, i) => (
              <li key={i}>{line}</li>
            ))}
            {!collapsed && more > 0 && <li className="stale-bundle-more">{t('還有 {n} 項', { n: more })}</li>}
          </ul>
        )}
        {(collapsible || showTranslate) && (
          <div className="stale-bundle-actions">
            {collapsible && (
              <button
                type="button"
                className="stale-bundle-expand"
                aria-expanded={!collapsed}
                onClick={() => setExpandedKey(collapsed ? fetchKey : null)}
              >
                {collapsed ? t('還有 {n} 項', { n: hiddenCount }) : t('收合')}
              </button>
            )}
            {showTranslate && (
              <button
                type="button"
                className="stale-bundle-translate"
                disabled={translateDisabled}
                aria-busy={translateBusy}
                onClick={onTranslate}
              >
                {translateLabel}
              </button>
            )}
          </div>
        )}
      </div>
    </div>
  )
}
