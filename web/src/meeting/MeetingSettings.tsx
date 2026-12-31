import { useEffect, useState } from 'react'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { projectCanCallForMeeting, setMeetingEntry } from './entry'
import { getMeetingSettingsApi, type MeetingSettingsChange, type MeetingSettingsValue } from './settingsApi'
import { DEFAULT_MEETING_ROLES, type MeetingRole } from './types'

const MAX_NAME_LEN = 20
const MAX_STYLE_LEN = 60
const BAD_NAME_RE = /[\x00-\x1f\x7f@"“”]/
const BAD_STYLE_RE = /[\x00-\x1f\x7f"'“”‘’]/

function cloneRoles(roles: [MeetingRole, MeetingRole]): [MeetingRole, MeetingRole] {
  return [{ ...roles[0] }, { ...roles[1] }]
}

export function MeetingSettings() {
  const t = useT()
  const [settings, setSettings] = useState<MeetingSettingsValue | null | undefined>(undefined)
  const [roles, setRoles] = useState<[MeetingRole, MeetingRole]>(() => cloneRoles(DEFAULT_MEETING_ROLES))
  const [project, setProject] = useState('')
  const [gainDB, setGainDB] = useState(0)
  const [lead, setLead] = useState('5')
  const [autoNew, setAutoNew] = useState(false)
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
          setRoles(cloneRoles(s.roles))
          setProject(s.project)
          setGainDB(s.output_gain_db ?? 0)
          setLead(String(s.lead_minutes))
          setAutoNew(Boolean(s.auto_join_new))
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

  const trimmed: [MeetingRole, MeetingRole] = [
    { id: 'a', name: roles[0].name.trim(), style: roles[0].style.trim() },
    { id: 'b', name: roles[1].name.trim(), style: roles[1].style.trim() },
  ]
  const nameValid = trimmed.map((r) => {
    const len = Array.from(r.name).length
    return len >= 1 && len <= MAX_NAME_LEN && !BAD_NAME_RE.test(r.name)
  })
  const styleValid = trimmed.map((r) => Array.from(r.style).length <= MAX_STYLE_LEN && !BAD_STYLE_RE.test(r.style))
  const duplicateNames = trimmed[0].name !== '' && trimmed[0].name === trimmed[1].name
  const leadValue = Number(lead)
  const leadValid = /^\d+$/.test(lead.trim()) && leadValue >= 1 && leadValue <= 15
  const valid = nameValid[0] && nameValid[1] && styleValid[0] && styleValid[1] && !duplicateNames && leadValid
  const rolesChanged =
    trimmed[0].name !== settings.roles[0].name ||
    trimmed[0].style !== settings.roles[0].style ||
    trimmed[1].name !== settings.roles[1].name ||
    trimmed[1].style !== settings.roles[1].style
  const change: MeetingSettingsChange = {
    ...(rolesChanged ? { roles: trimmed } : {}),
    ...(project !== settings.project ? { project } : {}),
    ...(gainDB !== (settings.output_gain_db ?? 0) ? { output_gain_db: gainDB } : {}),
    ...(leadValid && leadValue !== settings.lead_minutes ? { lead_minutes: leadValue } : {}),
    ...(autoNew !== Boolean(settings.auto_join_new) ? { auto_join_new: autoNew } : {}),
  }
  const dirty = Object.keys(change).length > 0
  const choices = projects
    .map((p) => ({ ...p, canCall: projectCanCallForMeeting(p, bots) }))
    .filter((p) => p.canCall || p.id === project)
    .map((p) => {
      const label = projects.some((o) => o.id !== p.id && o.label === p.label) ? `${p.label} · ${p.host}` : p.label
      return { id: p.id, label: p.canCall ? label : t('{name}（目前沒有可通話的成員）', { name: label }) }
    })

  const updateRole = (idx: 0 | 1, patch: Partial<Pick<MeetingRole, 'name' | 'style'>>) => {
    setRoles((prev) => {
      const next: [MeetingRole, MeetingRole] = [{ ...prev[0] }, { ...prev[1] }]
      next[idx] = { ...next[idx], ...patch }
      return next
    })
    if (note) setNote(null)
  }

  const save = () => {
    if (!valid || !dirty || busy) return
    setBusy(true)
    setNote(null)
    void getMeetingSettingsApi()
      .save(change)
      .then((r) => {
        if (r.ok) {
          setSettings(r.settings)
          setRoles(cloneRoles(r.settings.roles))
          setProject(r.settings.project)
          setGainDB(r.settings.output_gain_db ?? 0)
          setLead(String(r.settings.lead_minutes))
          setAutoNew(Boolean(r.settings.auto_join_new))
          setMeetingEntry(r.settings.project, r.settings.name, r.settings.roles)
          setNote({ ok: true, text: change.project === undefined ? t('已儲存，下一場會議生效。') : t('已儲存。') })
        } else {
          setNote({ ok: false, text: r.message || t('無法儲存，請再試一次') })
        }
      })
      .finally(() => setBusy(false))
  }

  const roleLabels = [t('角色 1'), t('角色 2')] as const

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
        <span className="hint">{t('只有這個專案的總管或專家會出現「加入會議」')}</span>
      </label>
      <label className="field">
        <span>{t('說話音量')}</span>
        <select
          data-testid="meeting-gain"
          value={gainDB}
          onChange={(e) => {
            setGainDB(Number(e.target.value))
            if (note) setNote(null)
          }}
        >
          <option value={0}>{t('原音')}</option>
          <option value={3}>{t('+3 dB')}</option>
          <option value={6}>{t('+6 dB')}</option>
        </select>
        <span className="hint">{t('改了從下一場會議開始生效')}</span>
      </label>
      <label className="field">
        <span>{t('提前幾分鐘自動加入')}</span>
        <input
          type="number"
          data-testid="meeting-lead-minutes"
          min={1}
          max={15}
          step={1}
          inputMode="numeric"
          value={lead}
          onChange={(e) => {
            setLead(e.target.value)
            if (note) setNote(null)
          }}
        />
        <span className="hint">{t('1 到 15 分鐘，預設 5 分鐘')}</span>
        {!leadValid ? <span className="hint" role="alert">{t('請填 1 到 15 的整數。')}</span> : null}
      </label>
      <div className="field">
        <label className="meeting-auto-new">
          <input
            type="checkbox"
            data-testid="meeting-auto-join-new"
            checked={autoNew}
            onChange={(e) => {
              setAutoNew(e.target.checked)
              if (note) setNote(null)
            }}
          />
          <span>{t('新會議預設自動加入')}</span>
        </label>
        <span className="hint">{t('打開後，新出現的會議會先勾好自動加入；不想參加的再勾「不用參加」。')}</span>
      </div>
      {([0, 1] as const).map((idx) => (
        <fieldset key={roles[idx].id} className="meeting-role-block" data-testid={`meeting-role-${roles[idx].id}`}>
          <legend>{roleLabels[idx]}</legend>
          <label className="field">
            <span>{t('會議中的名字')}</span>
            <input
              type="text"
              data-testid={idx === 0 ? 'meeting-name-input' : 'meeting-name-b-input'}
              value={roles[idx].name}
              maxLength={MAX_NAME_LEN}
              placeholder={DEFAULT_MEETING_ROLES[idx].name}
              onChange={(e) => updateRole(idx, { name: e.target.value })}
            />
            <span className="hint">{t('改了從下一場會議開始生效')}</span>
            {!nameValid[idx] ? <span className="hint" role="alert">{t('名字要 1 到 20 個字，不能有換行、@ 或雙引號。')}</span> : null}
          </label>
          <label className="field">
            <span>{t('聲音與說法')}</span>
            <input
              type="text"
              data-testid={idx === 0 ? 'meeting-style-input' : 'meeting-style-b-input'}
              value={roles[idx].style}
              maxLength={MAX_STYLE_LEN}
              placeholder={DEFAULT_MEETING_ROLES[idx].style}
              onChange={(e) => updateRole(idx, { style: e.target.value })}
            />
            <span className="hint">{t('進會議時會先跟它說這句話；留空就用原本的聲音')}</span>
            {!styleValid[idx] ? <span className="hint" role="alert">{t('最多 60 個字，不能有換行或引號。')}</span> : null}
          </label>
        </fieldset>
      ))}
      {duplicateNames ? <span className="hint" role="alert">{t('兩個角色的名字不能相同。')}</span> : null}
      <div className="form-actions">
        {note ? <span className={note.ok ? 'claude-api-note ok' : 'claude-api-note err'} role="status">{note.text}</span> : null}
        <button type="submit" className="btn primary" data-testid="meeting-name-save" disabled={busy || !dirty || !valid}>
          {t('儲存')}
        </button>
      </div>
    </form>
  )
}
