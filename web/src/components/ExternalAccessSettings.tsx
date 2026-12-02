import { useEffect, useRef, useState, useSyncExternalStore, type FormEvent } from 'react'
import { create } from 'qrcode'
import { INSECURE_CONNECTION, decodeExternalAccessSettings, fetchExternalAccess, fetchExternalDevices, revokeAllExternalDevices, revokeExternalDevice, setExternalAccess, type ExternalAccessChange, type ExternalAccessSettings, type ExternalDevice } from '../api/externalAccess'
import { ApiError } from '../api/types'
import { copyText } from '../lib/copyText'
import { getLangPref, langFromSearch, subscribeLang, useT } from '../lib/i18n'
import { ConfirmDialog } from './ConfirmDialog'
import './externalAccess.css'

function ConnectionQr({ url }: { url: string }) {
  const t = useT()
  const { modules } = create(url, { errorCorrectionLevel: 'M' })
  let path = ''
  modules.data.forEach((value, i) => {
    if (value) path += `M${i % modules.size},${Math.floor(i / modules.size)}h1v1h-1z`
  })
  return (
    <figure className="external-qr">
      <svg role="img" aria-label={t('其他裝置連線 QR code')} viewBox={`-4 -4 ${modules.size + 8} ${modules.size + 8}`} shapeRendering="crispEdges">
        <path d={path} fill="#111" />
      </svg>
      <figcaption>{t('用手機掃描以開啟網址')}</figcaption>
    </figure>
  )
}

export function ExternalAccessSettings() {
  const t = useT()
  const langPref = useSyncExternalStore(subscribeLang, getLangPref)
  const [settings, setSettings] = useState<ExternalAccessSettings | null>(null)
  const [devices, setDevices] = useState<ExternalDevice[]>([])
  const [editor, setEditor] = useState<'enable' | 'require' | 'password' | null>(null)
  const [requirePassword, setRequirePassword] = useState(true)
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState<'allow' | 'unprotect' | 'revoke' | null>(null)
  const [busy, setBusy] = useState(false)
  const [attempt, setAttempt] = useState(0)
  const [error, setError] = useState<string | null>(null)
  const [copied, setCopied] = useState<string | null>(null)
  const revision = useRef(0)
  const title = t('允許其他裝置連線')
  const warning = t('同一個網路上的任何人，不用密碼就能完全控制 AG Man，包括叫 bot 執行指令。只在信任的網路開啟。')
  const qrUrl = settings?.urls.find((url) => url.startsWith('https:')) ?? settings?.urls[0]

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

  const manageDevices = settings?.available && settings.require_password && settings.can_manage_password
  useEffect(() => {
    if (busy || !manageDevices) return
    let live = true
    void fetchExternalDevices().then(
      (entries) => { if (live) setDevices(entries) },
      () => { if (live) setDevices([]) },
    )
    return () => { live = false }
  }, [attempt, busy, manageDevices])

  const perform = async (work: () => Promise<void>) => {
    revision.current += 1
    setConfirm(null)
    setBusy(true)
    setError(null)
    try {
      await work()
      setAttempt((count) => count + 1)
    } catch (error) {
      if (error instanceof ApiError && error.status === 409 && typeof error.body.available === 'boolean') {
        setSettings(decodeExternalAccessSettings(error.body))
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

  const update = (change: ExternalAccessChange) => perform(async () => {
    setSettings(await setExternalAccess(change))
    setPassword('')
    setEditor(null)
  })

  const edit = (mode: typeof editor) => {
    setRequirePassword(true)
    setPassword('')
    setEditor(mode)
  }

  const submit = (event: FormEvent) => {
    event.preventDefault()
    if (editor === 'enable' && !requirePassword) {
      setConfirm('allow')
      return
    }
    const change: ExternalAccessChange = password ? { password } : {}
    if (editor === 'enable') Object.assign(change, { enabled: true, require_password: true })
    if (editor === 'require') change.require_password = true
    void update(change)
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
          disabled={!settings || busy || (!settings.enabled && !settings.supports_password)}
          aria-describedby="external-access-note"
          onChange={(event) => event.currentTarget.checked ? edit('enable') : void update({ enabled: false })}
        />
        {title}
      </label>
      <p id="external-access-note">{t('關閉時只有本機能連線，也會中斷其他裝置的連線（含 Tailscale Serve）。')}</p>
      {settings && !settings.supports_password && <p>{t('請更新 daemon，以設定外部裝置密碼。')}</p>}
      {settings?.enabled && <>
        <label className="external-access-label">
          <input
            type="checkbox"
            role="switch"
            checked={settings.require_password}
            disabled={!settings.can_manage_password || busy}
            onChange={(event) => event.currentTarget.checked ? edit('require') : setConfirm('unprotect')}
          />
          {t('其他裝置需要密碼')}
        </label>
        {!settings.require_password && <>
          <p className="external-access-warning">{warning}</p>
          {!settings.can_manage_password && <p>{t('請在本機啟用外部裝置的密碼保護。')}</p>}
        </>}
        {(location.protocol !== 'https:' || settings.urls.some((url) => url.startsWith('http:'))) &&
          <p className="external-access-warning">{location.protocol === 'https:'
            ? t('透過 HTTP 連線時，同網路的人可能攔到密碼，並拿去登入 HTTPS。請勿重複使用密碼。')
            : t.tr(INSECURE_CONNECTION)}</p>}
        {settings.can_manage_password && settings.require_password && <div className="external-access-actions">
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => edit('password')}>{t('更改連線密碼')}</button>
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setConfirm('revoke')}>{t('登出所有其他裝置')}</button>
        </div>}
        {manageDevices && devices.length > 0 && <ul className="external-access-urls" aria-label={t('已登入的其他裝置')}>
          {devices.map(({ id, origin, expires_at }) => (
            <li key={id}>
              <code>{origin}</code><time>{new Date(expires_at * 1000).toLocaleDateString()}</time>
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void perform(() => revokeExternalDevice(id))}>{t('登出裝置')}</button>
            </li>
          ))}
        </ul>}
        {!settings.available ? <p role="status">{waiting}</p> : qrUrl ? <div className="external-access-links">
          <ConnectionQr url={qrUrl} />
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
        </div> : <p>{t('目前沒有可用的外部網路位址。')}</p>}
        <p>{t('其他裝置若無法連線，請確認裝置位於同一網路或 Tailscale，並檢查防火牆。')}</p>
      </>}
      {editor && <form className="external-access-editor" onSubmit={submit}>
        {editor === 'enable' && <label className="external-access-label">
          <input type="checkbox" checked={requirePassword} onChange={(event) => setRequirePassword(event.target.checked)} />
          {t('其他裝置需要密碼')}
        </label>}
        {(editor !== 'enable' || requirePassword) && (editor === 'password' || !settings?.password_set) && <label>
          {t('新連線密碼')}
          <input type="password" value={password} onChange={(event) => setPassword(event.target.value)} maxLength={1024} autoComplete="new-password" required />
        </label>}
        {editor === 'password' && <p>{t('更改密碼後，所有其他裝置必須重新登入。')}</p>}
        {location.protocol !== 'https:' && <p className="external-access-warning">{t.tr(INSECURE_CONNECTION)}</p>}
        <div className="external-access-actions">
          <button type="submit" className="btn primary" disabled={busy}>{editor === 'enable' ? t('允許連線') : t('儲存')}</button>
          <button type="button" className="btn" onClick={() => edit(null)}>{t('取消')}</button>
        </div>
      </form>}
      {error && <p role="alert">{error}</p>}
      {error && !settings && <button type="button" className="btn btn-sm" onClick={() => { setError(null); setAttempt((count) => count + 1) }}>{t('重試')}</button>}
      <ConfirmDialog
        open={confirm !== null}
        title={confirm === 'revoke' ? t('登出所有其他裝置') : confirm === 'unprotect' ? t('關閉密碼保護') : title}
        body={confirm === 'revoke' ? t('所有其他裝置會立即登出，下次連線須再次輸入密碼。') : warning}
        confirmLabel={confirm === 'revoke' ? t('登出所有其他裝置') : confirm === 'unprotect' ? t('關閉密碼保護') : t('允許連線')}
        onConfirm={() => {
          if (confirm === 'revoke') void perform(revokeAllExternalDevices)
          else void update({ require_password: false, ...(confirm === 'allow' ? { enabled: true } : {}) })
        }}
        onCancel={() => setConfirm(null)}
      />
    </section>
  )
}
