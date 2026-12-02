import { useEffect, useState } from 'react'
import { fetchExternalAccess, setExternalAccess, type ExternalAccessSettings } from '../api/externalAccess'
import { ApiError } from '../api/types'
import { copyText } from '../lib/copyText'
import { useT } from '../lib/i18n'
import { ConfirmDialog } from './ConfirmDialog'
import './externalAccess.css'

export function ExternalAccessSettings() {
  const t = useT()
  const [settings, setSettings] = useState<ExternalAccessSettings | null>(null)
  const [confirming, setConfirming] = useState(false)
  const [busy, setBusy] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const [error, setError] = useState<string | null>(null)
  const [copied, setCopied] = useState<string | null>(null)
  const title = t('允許其他裝置連線')
  const warning = t('同一個網路上的任何人，不用密碼就能完全控制 AG Man，包括叫 bot 執行指令。只在信任的網路開啟。')

  useEffect(() => {
    let live = true
    fetchExternalAccess().then((result) => {
      if (live) setSettings(result)
    }).catch((error: unknown) => {
      if (live) setError(error instanceof Error ? error.message : String(error))
    })
    return () => { live = false }
  }, [attempt])

  const toggle = async (enabled: boolean) => {
    setConfirming(false)
    setBusy(true)
    setError(null)
    setCopied(null)
    try {
      setSettings(await setExternalAccess(enabled))
    } catch (error) {
      const detail = error instanceof ApiError && error.body.message ? error.body.message : error instanceof Error ? error.message : String(error)
      setError(t('無法變更外部連線設定：{error}', { error: detail }))
    } finally {
      setBusy(false)
    }
  }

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
          {settings.urls.length > 0 ? (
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
