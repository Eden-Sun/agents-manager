import { useEffect, useRef, useState } from 'react'
import { fetchDeployWhatsNew, type DeployWhatsNew, type WhatsNewRetryRefused } from '../api/whatsNew'
import { useT, type Lang } from '../lib/i18n'

export const AUTO_REASK_DELAY_MS = 10_000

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
  from: string | null
  to?: string | null
  lang: Lang
  scopeKey?: string | null
  fetchWhatsNew?: WhatsNewFetcher
  autoRetryDelayMs?: number
}

export function useWhatsNew({
  enabled,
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
  const autoReaskedKeyRef = useRef<string | null>(null)

  const fetchKey = enabled ? `${scopeKey ?? ''}|${from ?? ''}|${to ?? ''}|${lang}` : null

  useEffect(() => {
    if (!fetchKey) return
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
  }, [fetchKey, from, to, lang, fetchWhatsNew])

  const currentOutcome = outcome && outcome.key === fetchKey ? outcome : null
  const loading = Boolean(fetchKey) && currentOutcome === null
  const failed = currentOutcome?.failed === true
  const data = currentOutcome?.data && currentOutcome.data.items.length > 0 ? currentOutcome.data : null

  const permanentRefusal = data?.retryRefused === 'attempts_cap' || data?.retryRefused === 'disabled'

  useEffect(() => {
    if (!fetchKey || data?.source !== 'fallback' || permanentRefusal) return
    if (autoReaskedKeyRef.current === fetchKey) return
    let alive = true
    const opts = to ? { to } : undefined
    const id = setTimeout(() => {
      autoReaskedKeyRef.current = fetchKey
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
    }, autoRetryDelayMs)
    return () => {
      alive = false
      clearTimeout(id)
    }
  }, [fetchKey, from, to, lang, fetchWhatsNew, data?.source, permanentRefusal, autoRetryDelayMs])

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
  const translateRefused = activeTranslate?.status === 'refused' ? activeTranslate.refused : data?.retryRefused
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
