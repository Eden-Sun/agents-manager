import { useCallback, useEffect, useState } from 'react'
import { fetchMuseApiSettings, saveMuseApiSettings, type MuseApiPatch, type MuseApiSettings as Settings } from '../api/museApi'
import { publishMuseApiSettings } from '../lib/museChip'
import { useT } from '../lib/i18n'
import { zonedParts, zonedWallToEpochMs } from '../lib/timeZone'
import { fmtTime, useUserTimeZone } from '../lib/userTime'
import './claudeApiPanel.css'

function toZonedInput(iso: string, zone: string): string {
  const ms = Date.parse(iso)
  if (Number.isNaN(ms)) return ''
  const p = zonedParts(ms, zone)
  const pad = (n: number) => String(n).padStart(2, '0')
  return `${p.year}-${pad(p.month)}-${pad(p.day)}T${pad(p.hour)}:${pad(p.minute)}`
}

function toIso(wall: string, zone: string): string {
  if (!wall) return ''
  const ms = zonedWallToEpochMs(wall, zone)
  return ms === null ? wall : new Date(ms).toISOString()
}

export function MuseApiSettings() {
  const t = useT()
  const zone = useUserTimeZone()
  const [settings, setSettings] = useState<Settings | null | undefined>(undefined)
  const [enabled, setEnabled] = useState(false)
  const [keyFile, setKeyFile] = useState('')
  const [autoStop, setAutoStop] = useState(true)
  const [stopAtLocal, setStopAtLocal] = useState('')
  const [hideQuotaChip, setHideQuotaChip] = useState(false)
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null)

  const adopt = useCallback(
    (s: Settings) => {
      setSettings(s)
      setEnabled(s.enabled)
      setKeyFile(s.key_file)
      setAutoStop(s.auto_stop)
      setStopAtLocal(toZonedInput(s.stop_at, zone))
      setHideQuotaChip(Boolean(s.hide_quota_chip))
    },
    [zone],
  )

  useEffect(() => {
    let alive = true
    void fetchMuseApiSettings()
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
  }, [adopt])

  if (settings === undefined) return <p className="hint">{t('讀取中…')}</p>
  if (settings === null) {
    return (
      <p className="hint" data-testid="muse-api-unsupported">
        {t('Meta API 設定需要更新 daemon。')}
      </p>
    )
  }

  const stopAtIso = toIso(stopAtLocal, zone)
  const patch: MuseApiPatch = {}
  if (enabled !== settings.enabled) patch.enabled = enabled
  if (keyFile.trim() !== settings.key_file) patch.key_file = keyFile.trim()
  if (autoStop !== settings.auto_stop) patch.auto_stop = autoStop
  if (stopAtIso !== settings.stop_at) patch.stop_at = stopAtIso
  if (hideQuotaChip !== Boolean(settings.hide_quota_chip)) patch.hide_quota_chip = hideQuotaChip
  const dirty = Object.keys(patch).length > 0

  const resetCount = () => {
    setBusy(true)
    setNote(null)
    void saveMuseApiSettings({ reset_count: true })
      .then((r) => {
        if (r.ok) {
          setSettings(r.settings)
          publishMuseApiSettings(r.settings)
          setNote({ ok: true, text: t('已重新計數。') })
        } else {
          setNote({ ok: false, text: t('儲存失敗：{message}', { message: r.message }) })
        }
      })
      .finally(() => setBusy(false))
  }

  const save = () => {
    setBusy(true)
    setNote(null)
    void saveMuseApiSettings(patch)
      .then((r) => {
        if (r.ok) {
          adopt(r.settings)
          publishMuseApiSettings(r.settings)
          setNote({ ok: true, text: t('已儲存，立即生效。') })
        } else {
          setNote({ ok: false, text: t('儲存失敗：{message}', { message: r.message }) })
        }
      })
      .finally(() => setBusy(false))
  }

  return (
    <form
      className="form claude-api-panel muse-api-settings"
      data-testid="muse-api-settings"
      onSubmit={(e) => {
        e.preventDefault()
        if (!busy && dirty) save()
      }}
    >
      <p className="hint">{t('走 Meta API 的 bot（Muse (Claude) kind，模型 muse-ember-1.1-api）會用這把 key 按次計費。')}</p>
      <label className="claude-api-switch">
        <input type="checkbox" data-testid="muse-api-enabled" checked={enabled} disabled={!settings.key_present && !enabled} onChange={(e) => setEnabled(e.target.checked)} />
        <span>{t('啟用 Meta API（總開關）')}</span>
      </label>
      <label className="claude-api-switch">
        <input type="checkbox" data-testid="muse-api-hide-quota-chip" checked={hideQuotaChip} onChange={(e) => setHideQuotaChip(e.target.checked)} />
        <span>{t('隱藏頂部額度列的 Muse API 額度')}</span>
      </label>
      <p className="hint">{t('勾選後不在頂部額度列顯示「已用 $…」小卡，點開額度選單的「API 餘額」仍可查看，不影響 Muse bot 運作。')}</p>
      <label className="field">
        <span>
          {t('Meta API key 檔案')}{' '}
          <em data-testid="muse-api-key-status" className={settings.key_present ? 'claude-api-key ok' : 'claude-api-key'}>
            {settings.key_present ? t('已設定') : settings.key_error ? t('未設定（{error}）', { error: settings.key_error }) : t('未設定')}
          </em>
        </span>
        <input type="text" data-testid="muse-api-key-file" value={keyFile} autoComplete="off" spellCheck={false} onChange={(e) => setKeyFile(e.target.value)} />
        <span className="hint">{t('key 放在這個路徑的檔案裡（權限 600，一行）；不進設定檔、也不會顯示在這裡。')}</span>
      </label>
      <label className="claude-api-switch">
        <input type="checkbox" data-testid="muse-api-auto-stop" checked={autoStop} onChange={(e) => setAutoStop(e.target.checked)} />
        <span>{t('免費期結束自動停止')}</span>
      </label>
      <label className="field">
        <span>
          {t('自動停止時間')} <span data-testid="muse-api-zone">({zone})</span>
        </span>
        <input type="datetime-local" data-testid="muse-api-stop-at" value={stopAtLocal} disabled={!autoStop} onChange={(e) => setStopAtLocal(e.target.value)} />
        <span className="hint">{t('到這個時間會停掉所有走 Meta API 的 bot（進行中也停）；之後拒絕啟動與送出，排隊訊息保留。到點後的用量會被計費。')}</span>
      </label>
      {settings.auto_stop_due ? (
        <p className="hint err" data-testid="muse-api-due">
          {t('已自動停止：Meta API 的 bot 已停止、拒絕啟動與送出。取消勾選或把時間往後改即可再啟動。')}
        </p>
      ) : (
        <p className="hint" data-testid="muse-api-not-due">
          {t('尚未到期。')}
        </p>
      )}
      <p className="hint" data-testid="muse-api-count-since">
        {settings.count_since
          ? t('從 {time} 起計', { time: fmtTime(Date.parse(settings.count_since)) })
          : t('尚未重新計數，計入全部用量。')}
        {' '}
        <button type="button" className="btn" data-testid="muse-api-reset-count" disabled={busy} onClick={resetCount}>
          {t('重新計數')}
        </button>
      </p>
      <div className="form-actions">
        {note ? <span className={note.ok ? 'claude-api-note ok' : 'claude-api-note err'} role="status">{note.text}</span> : null}
        <button type="submit" className="btn primary" data-testid="muse-api-save" disabled={busy || !dirty}>
          {t('儲存')}
        </button>
      </div>
    </form>
  )
}
