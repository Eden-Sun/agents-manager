import { useCallback, useEffect, useState } from 'react'
import { rawTransport } from '../api/index'
import { ApiError } from '../api/types'
import { useT } from '../lib/i18n'
import './turboMode.css'

const PATH = '/settings/dangerous-rm'

const autoApproveOf = (v: unknown) => (v as { auto_approve?: unknown } | null)?.auto_approve === true

export function DangerousRmSettings() {
  const t = useT()
  const [on, setOn] = useState<boolean | null>(null)
  const [unsupported, setUnsupported] = useState(false)
  const [busy, setBusy] = useState(false)
  const [msg, setMsg] = useState<string | null>(null)

  const load = useCallback(() => {
    setMsg(null)
    rawTransport
      .request('GET', PATH)
      .then((v) => setOn(autoApproveOf(v)))
      .catch((e: unknown) => {
        if (e instanceof ApiError && e.status === 404) setUnsupported(true)
        else setMsg(e instanceof Error ? e.message : String(e))
      })
  }, [])

  useEffect(load, [load])

  const save = async (next: boolean) => {
    const before = on
    setOn(next)
    setBusy(true)
    setMsg(null)
    try {
      setOn(autoApproveOf(await rawTransport.request('PUT', PATH, { auto_approve: next })))
    } catch (e) {
      setOn(before)
      setMsg(e instanceof Error ? e.message : t('操作失敗'))
    } finally {
      setBusy(false)
    }
  }

  if (unsupported) return null

  return (
    <section className="turbo-settings" aria-label={t('防誤刪確認框')}>
      <h4 className="turbo-settings-title">{t('防誤刪確認框')}</h4>
      <label className="turbo-settings-check turbo-settings-main">
        <input type="checkbox" checked={on ?? false} disabled={busy || on === null} onChange={(e) => void save(e.target.checked)} />
        <span>{t('自動同意防誤刪確認框（Dangerous rm）')}</span>
      </label>
      <p className="turbo-settings-note">{t('目標可能變成 / 或家目錄的指令一律不自動同意，仍要你本人回答；變數寫成 ${VAR:?}，或同一行指令先指定成絕對路徑（D=/a/b; rm …）時視為非空。')}</p>
      {msg ? <p className="turbo-settings-error" role="alert">{msg}</p> : null}
    </section>
  )
}
