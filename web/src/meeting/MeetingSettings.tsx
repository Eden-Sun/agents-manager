import { useEffect, useState } from 'react'
import { useT } from '../lib/i18n'
import { getMeetingSettingsApi, type MeetingSettingsValue } from './settingsApi'
import { DEFAULT_MEETING_NAME } from './types'

const MAX_NAME_LEN = 20

export function MeetingSettings() {
  const t = useT()
  const [settings, setSettings] = useState<MeetingSettingsValue | null | undefined>(undefined)
  const [name, setName] = useState(DEFAULT_MEETING_NAME)
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null)

  useEffect(() => {
    let alive = true
    void getMeetingSettingsApi()
      .get()
      .then((s) => {
        if (!alive) return
        setSettings(s)
        if (s) setName(s.name)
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
      <p className="hint" data-testid="meeting-settings-unsupported">
        {t('會議名字設定需要更新系統後使用。')}
      </p>
    )
  }

  const trimmed = name.trim()
  const runeLen = Array.from(trimmed).length
  const valid = runeLen >= 1 && runeLen <= MAX_NAME_LEN
  const dirty = trimmed !== settings.name

  const save = () => {
    if (!valid || !dirty || busy) return
    setBusy(true)
    setNote(null)
    void getMeetingSettingsApi()
      .save(trimmed)
      .then((r) => {
        if (r.ok) {
          setSettings(r.settings)
          setName(r.settings.name)
          setNote({ ok: true, text: t('已儲存，下一場會議生效。') })
        } else {
          setNote({ ok: false, text: r.message || t('無法儲存，請再試一次') })
        }
      })
      .finally(() => setBusy(false))
  }

  return (
    <form
      className="form claude-api-panel meeting-settings"
      data-testid="meeting-settings"
      onSubmit={(e) => {
        e.preventDefault()
        save()
      }}
    >
      <label className="field">
        <span>{t('會議中的名字')}</span>
        <input
          type="text"
          data-testid="meeting-name-input"
          value={name}
          maxLength={MAX_NAME_LEN}
          placeholder={DEFAULT_MEETING_NAME}
          onChange={(e) => {
            setName(e.target.value)
            if (note) setNote(null)
          }}
        />
        <span className="hint">{t('改了從下一場會議開始生效')}</span>
        {!valid ? <span className="hint" role="alert">{t('請輸入 1 到 20 個字。')}</span> : null}
      </label>
      <div className="form-actions">
        {note ? <span className={note.ok ? 'claude-api-note ok' : 'claude-api-note err'} role="status">{note.text}</span> : null}
        <button type="submit" className="btn primary" data-testid="meeting-name-save" disabled={busy || !dirty || !valid}>
          {t('儲存')}
        </button>
      </div>
    </form>
  )
}
