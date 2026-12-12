import { useEffect, useState } from 'react'
import { fetchGeminiApiSettings, saveGeminiApiSettings, type GeminiApiPatch, type GeminiApiSettings as Settings } from '../api/geminiApi'
import { useT } from '../lib/i18n'
import { usd } from './messageTranslationConstants'
import './claudeApiPanel.css'

export function GeminiApiSettings() {
  const t = useT()
  const [settings, setSettings] = useState<Settings | null | undefined>(undefined)
  const [enabled, setEnabled] = useState(false)
  const [keyFile, setKeyFile] = useState('')
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null)

  const adopt = (s: Settings) => {
    setSettings(s)
    setEnabled(s.enabled)
    setKeyFile(s.key_file)
  }

  useEffect(() => {
    let alive = true
    void fetchGeminiApiSettings()
      .then((s) => {
        if (!alive) return
        if (s) adopt(s)
        else setSettings(null)
      })
      .catch(() => {
        if (alive) setSettings(null)
      })
    return () => {
      alive = false
    }
  }, [])

  if (settings === undefined) return <p className="hint">{t('讀取中…')}</p>
  if (settings === null) {
    return (
      <p className="hint" data-testid="gemini-api-unsupported">
        {t('Gemini API 設定需要更新 daemon。')}
      </p>
    )
  }

  const patch: GeminiApiPatch = {}
  if (enabled !== settings.enabled) patch.enabled = enabled
  if (keyFile.trim() !== settings.key_file) patch.key_file = keyFile.trim()
  const dirty = Object.keys(patch).length > 0

  const save = () => {
    setBusy(true)
    setNote(null)
    void saveGeminiApiSettings(patch)
      .then((r) => {
        if (r.ok) {
          adopt(r.settings)
          setNote({ ok: true, text: t('已儲存，立即生效。') })
        } else {
          setNote({ ok: false, text: t('儲存失敗：{message}', { message: r.message }) })
        }
      })
      .finally(() => setBusy(false))
  }

  return (
    <form
      className="form claude-api-panel gemini-api-settings"
      data-testid="gemini-api-settings"
      onSubmit={(e) => {
        e.preventDefault()
        if (!busy && dirty) save()
      }}
    >
      <p className="hint">{t('Gemini 只走 API（按 API 計費）：翻譯群組可改用 Gemini，其他用途一律留在 Claude。預設關閉。')}</p>
      {settings.credit_exhausted ? (
        <p className="hint err" data-testid="gemini-api-exhausted">
          {t('Gemini 額度用完：翻譯的 Gemini 請求會失敗並改用 Claude。')}
          <a href="https://ai.studio/projects" target="_blank" rel="noreferrer">
            {t('到 AI Studio 儲值')}
          </a>
          {settings.credit_exhausted_since ? t('（自 {since} 起）', { since: settings.credit_exhausted_since.slice(0, 19).replace('T', ' ') }) : ''}
        </p>
      ) : null}
      <label className="claude-api-switch">
        <input type="checkbox" data-testid="gemini-api-enabled" checked={enabled} disabled={!settings.key_present && !enabled} onChange={(e) => setEnabled(e.target.checked)} />
        <span>{t('啟用 Gemini API（總開關）')}</span>
      </label>
      <label className="field">
        <span>
          {t('Gemini API key')}{' '}
          <em data-testid="gemini-api-key-status" className={settings.key_present ? 'claude-api-key ok' : 'claude-api-key'}>
            {settings.key_present ? t('已設定') : settings.key_error ? t('未設定（{error}）', { error: settings.key_error }) : t('未設定')}
          </em>
        </span>
        <input type="text" data-testid="gemini-api-key-file" value={keyFile} autoComplete="off" spellCheck={false} onChange={(e) => setKeyFile(e.target.value)} />
        <span className="hint">{t('key 放在這個路徑的檔案裡（權限 600，一行）；不進設定檔、也不會顯示在這裡。')}</span>
      </label>
      <p className="hint" data-testid="gemini-api-spent">
        {t('Gemini 本月花費 {spent}。', { spent: usd(settings.spent_month_usd) })}
      </p>
      <p className="hint">
        <a href="https://ai.studio/projects" target="_blank" rel="noreferrer">
          {t('AI Studio 專案與額度')}
        </a>
      </p>
      <div className="form-actions">
        {note ? <span className={note.ok ? 'claude-api-note ok' : 'claude-api-note err'} role="status">{note.text}</span> : null}
        <button type="submit" className="btn primary" data-testid="gemini-api-save" disabled={busy || !dirty}>
          {t('儲存')}
        </button>
      </div>
    </form>
  )
}
