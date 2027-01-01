import { useEffect, useState } from 'react'
import { fetchWindowsBackground, setWindowsAutostart, stopWindowsDaemon, type WindowsBackground } from '../api/windowsBackground'
import { ApiError } from '../api/types'
import { useT } from '../lib/i18n'
import { ConfirmDialog } from './ConfirmDialog'
import './externalAccess.css'

export function WindowsBackgroundSettings() {
  const t = useT()
  const [state, setState] = useState<WindowsBackground | null>(null)
  const [busy, setBusy] = useState(false)
  const [confirming, setConfirming] = useState(false)
  const [stopped, setStopped] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [attempt, setAttempt] = useState(0)

  const message = (e: unknown) =>
    e instanceof ApiError && e.body.message ? e.body.message : e instanceof Error ? e.message : String(e)

  useEffect(() => {
    let live = true
    fetchWindowsBackground().then(
      (next) => live && setState(next),
      (e: unknown) => live && setError(message(e)),
    )
    return () => { live = false }
  }, [attempt])

  const run = async (action: () => Promise<void>) => {
    setBusy(true)
    setError(null)
    try {
      await action()
    } catch (e) {
      setError(message(e))
    } finally {
      setBusy(false)
    }
  }
  const setAutostart = (enabled: boolean) => void run(async () => setState(await setWindowsAutostart(enabled)))
  const stop = () => {
    setConfirming(false)
    void run(async () => {
      await stopWindowsDaemon()
      setStopped(true)
    })
  }

  const title = t('背景執行')
  const restart = t('要再啟動：雙擊 agents-managerd.exe，或在 PowerShell 執行 .\\agents-managerd.exe start。')

  return (
    <section className="external-access windows-background" aria-labelledby="windows-background-title">
      <h3 id="windows-background-title">{title}</h3>
      {stopped ? (
        <p role="status">{t('AG Man 已停止，這個頁面不會再更新。')} {restart}</p>
      ) : state ? (
        <>
          <p role="status">
            {state.mode === 'background'
              ? t('目前在背景執行，關掉視窗不影響。')
              : t('目前在主控台視窗執行，關掉那個視窗就會停止。想在背景執行：先停止，再執行 .\\agents-managerd.exe start。')}
          </p>
          <label className="external-access-label">
            <input
              type="checkbox"
              role="switch"
              checked={state.autostart !== 'off'}
              disabled={busy}
              aria-describedby="windows-autostart-note"
              onChange={(e) => setAutostart(e.currentTarget.checked)}
            />
            {t('隨 Windows 啟動')}
          </label>
          <p id="windows-autostart-note">{t('登入 Windows 後在背景啟動，不開瀏覽器。只影響你的帳號。')}</p>
          {state.autostart === 'stale' && (
            <div className="windows-background-stale">
              <p className="external-access-warning">
                {state.autostart_path_exists
                  ? t('隨 Windows 啟動指向另一個程式：{path}', { path: state.autostart_path })
                  : t('隨 Windows 啟動指向的檔案已經不在：{path}', { path: state.autostart_path })}
              </p>
              <button type="button" className="btn btn-sm" disabled={busy} onClick={() => setAutostart(true)}>
                {t('改用目前的程式')}
              </button>
            </div>
          )}
          <div>
            <button type="button" className="btn btn-sm danger" disabled={busy} onClick={() => setConfirming(true)}>
              {t('停止 AG Man')}
            </button>
          </div>
        </>
      ) : null}
      {error && <p role="alert">{error}</p>}
      {error && !state && (
        <button type="button" className="btn btn-sm" onClick={() => { setError(null); setAttempt((n) => n + 1) }}>{t('重試')}</button>
      )}
      <ConfirmDialog
        open={confirming}
        danger
        title={t('停止 AG Man')}
        body={<>{t('停止後網頁和手機都無法使用。執行中的 Bot 會在 herdr 裡繼續跑，AG Man 重新啟動後接回。')} {restart}</>}
        confirmLabel={t('停止')}
        onConfirm={stop}
        onCancel={() => setConfirming(false)}
      />
    </section>
  )
}
