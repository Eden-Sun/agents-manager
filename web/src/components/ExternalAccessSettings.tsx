import { useEffect, useRef, useState, useSyncExternalStore } from 'react'
import { fetchExternalAccess, setExternalAccess, type ExternalAccessSettings } from '../api/externalAccess'
import { ApiError } from '../api/types'
import { copyText } from '../lib/copyText'
import { getLangPref, langFromSearch, subscribeLang, useT } from '../lib/i18n'
import { ConfirmDialog } from './ConfirmDialog'
import './externalAccess.css'

export function ExternalAccessSettings() {
  const t = useT()
  const langPref = useSyncExternalStore(subscribeLang, getLangPref)
  const [settings, setSettings] = useState<ExternalAccessSettings | null>(null)
  const [confirming, setConfirming] = useState(false)
  const [busy, setBusy] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const [error, setError] = useState<string | null>(null)
  const [copied, setCopied] = useState<string | null>(null)
  const revision = useRef(0)
  const title = t('允許其他裝置連線')
  const warning = t('同一個網路上的任何人，不用密碼就能完全控制 AG Man，包括叫 bot 執行指令。只在信任的網路開啟。')

  useEffect(() => {
    if (busy) return
    let live = true
    let loaded = false
    let loadError: string | undefined
    let timer: ReturnType<typeof setTimeout> | undefined
    const current = revision.current
    const load = async () => {
      try {
        const result = await fetchExternalAccess()
        if (live && revision.current === current) {
          loaded = true
          setSettings(result)
          if (loadError !== undefined) {
            const resolved = loadError
            setError(previous => previous === resolved ? null : previous)
            loadError = undefined
          }
        }
      } catch (error) {
        if (live && revision.current === current && !loaded && loadError === undefined) {
          const detail = error instanceof Error ? error.message : String(error)
          loadError = detail
          setError(previous => previous ?? detail)
        }
      }
      if (live && revision.current === current) timer = setTimeout(() => void load(), 2000)
    }
    void load()
    return () => { live = false; clearTimeout(timer) }
  }, [attempt, busy])

  const toggle = async (enabled: boolean) => {
    revision.current += 1
    setConfirming(false)
    setBusy(true)
    setError(null)
    setCopied(null)
    try {
      setSettings(await setExternalAccess(enabled))
    } catch (error) {
      if (error instanceof ApiError && error.status === 409) {
        const { enabled, available, urls } = error.body
        if (typeof enabled === 'boolean' && typeof available === 'boolean'
          && Array.isArray(urls) && urls.every((url): url is string => typeof url === 'string')) {
          setSettings({ enabled, available, urls })
        }
      }
      const detail = error instanceof ApiError && error.body.message ? error.body.message : error instanceof Error ? error.message : String(error)
      setError(t('無法變更外部連線設定：{error}', { error: detail }))
    } finally {
      setBusy(false)
    }
  }

  const systemLocale = langPref === 'system' && typeof window !== 'undefined' && !langFromSearch(window.location.search)
    ? (navigator.languages?.[0] ?? navigator.language)
    : ''
  const waiting = /^ja(?:-|$)/i.test(systemLocale)
    ? <span lang="ja">有効です。ネットワークを待機しています。</span>
    : /^zh-(?:hans|cn|sg)(?:-|$)/i.test(systemLocale)
      ? <span lang="zh-Hans">已启用，等待网络。</span>
      : t('已啟用，等待網路。')

  const copy = async (url: string) => {
    if (await copyText(url)) setCopied(url)
    else setError(t('無法複製網址，請選取網址後手動複製。'))
  }

  return (
    <section className="external-access" aria-labelledby="external-access-title">
      <label className="external-access-label" id="external-access-title">
        <input
          type="checkbox"
          role="switch"
          checked={settings?.enabled ?? false}
          disabled={settings === null || busy}
          aria-describedby="external-access-note"
          onChange={(event) => {
            if (event.currentTarget.checked) setConfirming(true)
            else void toggle(false)
          }}
        />
        {title}
      </label>
      <p id="external-access-note">{t('關閉時只有本機能連線，也會中斷其他裝置的連線（含 Tailscale Serve）。')}</p>
      {settings?.enabled && (
        <>
          <p className="external-access-warning">{warning}</p>
          {!settings.available ? <p role="status">{waiting}</p> : settings.urls.length > 0 ? (
            <ul className="external-access-urls">
              {settings.urls.map((url) => (
                <li key={url}>
                  <code>{url}</code>
                  <button type="button" className="btn btn-sm" onClick={() => void copy(url)}>
                    {copied === url ? t('已複製') : t('複製網址')}
                  </button>
                </li>
              ))}
            </ul>
          ) : <p>{t('目前沒有可用的外部網路位址。')}</p>}
          <p>{t('其他裝置若無法連線，請確認裝置位於同一網路或 Tailscale，並檢查防火牆。')}</p>
        </>
      )}
      {error && <p role="alert">{error}</p>}
      {error && !settings && <button type="button" className="btn btn-sm" onClick={() => { setError(null); setAttempt((n) => n + 1) }}>{t('重試')}</button>}
      <ConfirmDialog
        open={confirming}
        title={title}
        body={warning}
        confirmLabel={t('允許連線')}
        onConfirm={() => void toggle(true)}
        onCancel={() => setConfirming(false)}
      />
    </section>
  )
}
