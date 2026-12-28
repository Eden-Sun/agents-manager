import { useEffect, useState } from 'react'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { projectLead, setMeetingEntry } from './entry'
import { getMeetingSettingsApi, type MeetingSettingsChange, type MeetingSettingsValue } from './settingsApi'
import { DEFAULT_MEETING_NAME, DEFAULT_MEETING_STYLE } from './types'

const MAX_NAME_LEN = 20
const MAX_STYLE_LEN = 60
const BAD_STYLE_RE = /[\x00-\x1f\x7f"'“”‘’]/

export function MeetingSettings() {
  const t = useT()
  const [settings, setSettings] = useState<MeetingSettingsValue | null | undefined>(undefined)
  const [name, setName] = useState(DEFAULT_MEETING_NAME)
  const [style, setStyle] = useState(DEFAULT_MEETING_STYLE)
  const [project, setProject] = useState('')
  const projects = useStore((s) => s.projects)
  const bots = useStore((s) => s.bots)
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null)

  useEffect(() => {
    let alive = true
    void getMeetingSettingsApi()
      .get()
      .then((s) => {
        if (!alive) return
        setSettings(s)
        if (s) {
          setName(s.name)
          setStyle(s.style)
          setProject(s.project)
        }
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
  const nameValid = runeLen >= 1 && runeLen <= MAX_NAME_LEN
  const trimmedStyle = style.trim()
  const styleValid = Array.from(trimmedStyle).length <= MAX_STYLE_LEN && !BAD_STYLE_RE.test(trimmedStyle)
  const valid = nameValid && styleValid
  const change: MeetingSettingsChange = {
    ...(trimmed !== settings.name ? { name: trimmed } : {}),
    ...(trimmedStyle !== settings.style ? { style: trimmedStyle } : {}),
    ...(project !== settings.project ? { project } : {}),
  }
  const dirty = Object.keys(change).length > 0
  const choices = projects
    .map((p) => ({ ...p, canCall: Boolean(projectLead(p, bots)?.voiceCall) }))
    .filter((p) => p.canCall || p.id === project)
    .map((p) => {
      const label = projects.some((o) => o.id !== p.id && o.label === p.label) ? `${p.label} · ${p.host}` : p.label
      return { id: p.id, label: p.canCall ? label : t('{name}（總管目前不能通話）', { name: label }) }
    })

  const save = () => {
    if (!valid || !dirty || busy) return
    setBusy(true)
    setNote(null)
    void getMeetingSettingsApi()
      .save(change)
      .then((r) => {
        if (r.ok) {
          setSettings(r.settings)
          setName(r.settings.name)
          setStyle(r.settings.style)
          setProject(r.settings.project)
          setMeetingEntry(r.settings.project, r.settings.name)
          setNote({ ok: true, text: change.project === undefined ? t('已儲存，下一場會議生效。') : t('已儲存。') })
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
        <span>{t('可以加入會議的專案')}</span>
        <select
          data-testid="meeting-project"
          value={project}
          onChange={(e) => {
            setProject(e.target.value)
            if (note) setNote(null)
          }}
        >
          <option value="">{t('都不要')}</option>
          {choices.map((p) => (
            <option key={p.id} value={p.id}>{p.label}</option>
          ))}
        </select>
        <span className="hint">{t('只有這個專案的總管會出現「加入會議」')}</span>
      </label>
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
        {!nameValid ? <span className="hint" role="alert">{t('請輸入 1 到 20 個字。')}</span> : null}
      </label>
      <label className="field">
        <span>{t('聲音與說法')}</span>
        <input
          type="text"
          data-testid="meeting-style-input"
          value={style}
          maxLength={MAX_STYLE_LEN}
          placeholder={DEFAULT_MEETING_STYLE}
          onChange={(e) => {
            setStyle(e.target.value)
            if (note) setNote(null)
          }}
        />
        <span className="hint">{t('進會議時會先跟它說這句話；留空就用原本的聲音')}</span>
        {!styleValid ? <span className="hint" role="alert">{t('最多 60 個字，不能有換行或引號。')}</span> : null}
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
