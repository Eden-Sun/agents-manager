import { useEffect, useRef, useState } from 'react'
import { fetchDeployWhatsNew, type DeployWhatsNew, type WhatsNewRetryRefused } from '../api/whatsNew'
import { useT, type Lang } from '../lib/i18n'

export const AUTO_REASK_DELAY_MS = 10_000
export const BUSY_REASK_DELAY_MS = 3_000
export const BUSY_REASK_MAX = 3

export type WhatsNewFetcher = (
  from: string | null,
  lang: Lang,
  opts?: { to?: string | null; retry?: boolean },
) => Promise<DeployWhatsNew | null>

type TranslateState = {
  key: string
  status: 'busy' | 'failed' | 'refused'
  refused?: WhatsNewRetryRefused
}

type FetchOutcome = {
  key: string
  data: DeployWhatsNew | null
  failed: boolean
}

export interface UseWhatsNewOptions {
  enabled: boolean
  paused?: boolean
  from: string | null
  to?: string | null
  lang: Lang
  scopeKey?: string | null
  fetchWhatsNew?: WhatsNewFetcher
  autoRetryDelayMs?: number
}

export function useWhatsNew({
  enabled,
  paused = false,
  from,
  to = null,
  lang,
  scopeKey = '',
  fetchWhatsNew = fetchDeployWhatsNew,
  autoRetryDelayMs = AUTO_REASK_DELAY_MS,
}: UseWhatsNewOptions) {
  const t = useT()
  const [outcome, setOutcome] = useState<FetchOutcome | null>(null)
  const [expandedKey, setExpandedKey] = useState<string | null>(null)
  const [translateState, setTranslateState] = useState<TranslateState | null>(null)
  const autoReaskRef = useRef<{ key: string; count: number } | null>(null)

  const fetchKey = enabled ? `${scopeKey ?? ''}|${from ?? ''}|${to ?? ''}|${lang}` : null

  const loadedKeyRef = useRef<string | null>(null)
  useEffect(() => {
    loadedKeyRef.current = outcome && !outcome.failed ? outcome.key : null
  }, [outcome])

  useEffect(() => {
    if (!fetchKey || paused || loadedKeyRef.current === fetchKey) return
    let alive = true
    const opts = to ? { to } : undefined
    void fetchWhatsNew(from, lang, opts).then(
      (res) => {
        if (!alive) return
        if (res && res.items.length > 0) setOutcome({ key: fetchKey, data: res, failed: false })
        else setOutcome({ key: fetchKey, data: res, failed: res === null })
      },
      () => {
        if (alive) setOutcome({ key: fetchKey, data: null, failed: true })
      },
    )
    return () => {
      alive = false
    }
  }, [fetchKey, paused, from, to, lang, fetchWhatsNew])

  const currentOutcome = outcome && outcome.key === fetchKey ? outcome : null
  const loading = Boolean(fetchKey) && !paused && currentOutcome === null
  const failed = currentOutcome?.failed === true
  const data = currentOutcome?.data && currentOutcome.data.items.length > 0 ? currentOutcome.data : null

  const permanentRefusal = data?.retryRefused === 'attempts_cap' || data?.retryRefused === 'disabled'
  const busyRefusal = data?.retryRefused === 'busy'

  useEffect(() => {
    if (!fetchKey || paused || data?.source !== 'fallback' || permanentRefusal) return
    const reasks = autoReaskRef.current?.key === fetchKey ? autoReaskRef.current.count : 0
    if (reasks >= (busyRefusal ? BUSY_REASK_MAX : 1)) return
    let alive = true
    const opts = to ? { to } : undefined
    const delay = busyRefusal ? Math.min(autoRetryDelayMs, BUSY_REASK_DELAY_MS) : autoRetryDelayMs
    const id = setTimeout(() => {
      autoReaskRef.current = { key: fetchKey, count: reasks + 1 }
      void fetchWhatsNew(from, lang, opts).then(
        (res) => {
          if (!alive || !res || res.items.length === 0) return
          setOutcome({ key: fetchKey, data: res, failed: false })
          if (res.source === 'summary') {
            setTranslateState((cur) => (cur?.key === fetchKey ? null : cur))
          }
        },
        () => {},
      )
    }, delay)
    return () => {
      alive = false
      clearTimeout(id)
    }
  }, [fetchKey, paused, from, to, lang, fetchWhatsNew, currentOutcome, data?.source, permanentRefusal, busyRefusal, autoRetryDelayMs])

  const activeTranslate = translateState && translateState.key === fetchKey ? translateState : null
  const showTranslate = data?.source === 'fallback' && lang !== 'en'

  const refusedText = (why: WhatsNewRetryRefused | undefined) => {
    if (why === 'attempts_cap') return t('已達翻譯上限')
    if (why === 'disabled') return t('翻譯功能未開啟')
    return t('翻譯次數已達上限，請稍後再試')
  }

  const onTranslate = () => {
    if (!fetchKey || activeTranslate?.status === 'busy') return
    setTranslateState({ key: fetchKey, status: 'busy' })
    const opts = to ? { to, retry: true } : { retry: true }
    void fetchWhatsNew(from, lang, opts).then(
      (res) => {
        if (res && res.items.length > 0) {
          setOutcome({ key: fetchKey, data: res, failed: false })
        }
        if (res && res.source === 'summary' && res.items.length > 0) {
          setTranslateState(null)
          return
        }
        if (res?.retryRefused === 'busy') {
          setTranslateState(null)
          return
        }
        if (res?.retryRefused) {
          setTranslateState({ key: fetchKey, status: 'refused', refused: res.retryRefused })
          return
        }
        setTranslateState({ key: fetchKey, status: 'failed' })
      },
      () => {
        setTranslateState({ key: fetchKey, status: 'failed' })
      },
    )
  }

  const translateBusy = activeTranslate?.status === 'busy'
  const rawRefused = activeTranslate?.status === 'refused' ? activeTranslate.refused : data?.retryRefused
  const translateRefused = rawRefused === 'busy' ? undefined : rawRefused
  const translateDisabled = translateBusy || translateRefused === 'attempts_cap' || translateRefused === 'disabled'
  const translateLabel = translateBusy
    ? t('翻譯中…')
    : translateRefused
      ? refusedText(translateRefused)
      : activeTranslate?.status === 'failed'
        ? t('翻譯失敗，再試一次')
        : t('翻譯')

  const expanded = expandedKey === fetchKey
  const toggleExpanded = () => setExpandedKey(expanded ? null : fetchKey)

  return {
    data,
    loading,
    failed,
    expanded,
    toggleExpanded,
    showTranslate,
    translateBusy,
    translateDisabled,
    translateLabel,
    onTranslate,
  }
}
