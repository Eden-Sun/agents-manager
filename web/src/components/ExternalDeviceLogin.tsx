import { useState, type FormEvent } from 'react'
import { externalDeviceLogin } from '../api'
import { INSECURE_CONNECTION } from '../api/externalAccess'
import { ApiError } from '../api/types'
import { useT } from '../lib/i18n'
import './externalAccess.css'

export function ExternalDeviceLogin({ onLogin }: { onLogin: () => Promise<void> }) {
  const t = useT()
  const [password, setPassword] = useState('')
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)
  const [storageBlocked, setStorageBlocked] = useState(false)

  const submit = async (event: FormEvent) => {
    event.preventDefault()
    if (busy) return
    setBusy(true)
    setError('')
    try {
      const saved = await externalDeviceLogin(password)
      setPassword('')
      if (saved) await onLogin()
      else setStorageBlocked(true)
    } catch (error) {
      setError(error instanceof ApiError && error.status === 429 ? t('登入嘗試過多，請稍後再試。') : t('登入失敗，請確認密碼後再試。'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <main className="boot">
      <form className="boot-card external-login" onSubmit={(event) => void submit(event)}>
        <h1>{t('其他裝置登入')}</h1>
        <p>Agents Manager</p>
        {location.protocol !== 'https:' && <p className="external-access-warning">{t.tr(INSECURE_CONNECTION)}</p>}
        {storageBlocked ? <>
          <p role="status">{t('瀏覽器無法儲存登入狀態，這次只會記住此分頁。')}</p>
          <button className="btn primary" type="button" onClick={() => void onLogin()}>{t('繼續')}</button>
        </> : <>
          <label>
            {t('連線密碼')}
            <input type="password" value={password} maxLength={1024} onChange={(event) => setPassword(event.target.value)} autoComplete="current-password" required />
          </label>
          {error && <p role="alert">{error}</p>}
          <button className="btn primary" disabled={busy} type="submit">{t('登入')}</button>
        </>}
      </form>
    </main>
  )
}
