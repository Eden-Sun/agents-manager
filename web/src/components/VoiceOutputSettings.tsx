import { useEffect, useState } from 'react'
import { fetchVoiceOutputSettings, saveVoiceOutputSettings, type VoiceOutputPatch, type VoiceOutputSettings as Settings } from '../api/speech'
import { useT } from '../lib/i18n'
import { plainErrMsg } from '../lib/errText'
import { setVoiceOutput } from './speechPlayer'
import './claudeApiPanel.css'

export function VoiceOutputSettings() {
  const t = useT()
  const [settings, setSettings] = useState<Settings | null | undefined>(undefined)
  const [enabled, setEnabled] = useState(false)
  const [voice, setVoice] = useState('')
  const [model, setModel] = useState('')
  const [speed, setSpeed] = useState('1')
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null)

  const adopt = (s: Settings) => {
    setSettings(s)
    setEnabled(s.enabled)
    setVoice(s.voice)
    setModel(s.model)
    setSpeed(String(s.speed))
  }

  useEffect(() => {
    let alive = true
    void fetchVoiceOutputSettings()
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
      <p className="hint" data-testid="voice-output-unsupported">
        {t('語音朗讀設定需要更新 daemon。')}
      </p>
    )
  }

  const speedNum = Number(speed)
  const speedOk = Number.isFinite(speedNum) && speedNum >= settings.min_speed && speedNum <= settings.max_speed
  const patch: VoiceOutputPatch = {}
  if (enabled !== settings.enabled) patch.enabled = enabled
  if (voice !== settings.voice) patch.voice = voice
  if (model !== settings.model) patch.model = model
  if (speedOk && speedNum !== settings.speed) patch.speed = speedNum
  const dirty = Object.keys(patch).length > 0

  const save = () => {
    setBusy(true)
    setNote(null)
    void saveVoiceOutputSettings(patch)
      .then((s) => {
        if (!s) throw new Error(t('daemon 回了看不懂的內容'))
        adopt(s)
        setVoiceOutput(s)
        setNote({ ok: true, text: t('已儲存，立即生效。') })
      })
      .catch((e: unknown) => setNote({ ok: false, text: t('儲存失敗：{message}', { message: plainErrMsg(e) }) }))
      .finally(() => setBusy(false))
  }

  return (
    <form
      className="form claude-api-panel voice-output-settings"
      data-testid="voice-output-settings"
      onSubmit={(e) => {
        e.preventDefault()
        if (!busy && dirty && speedOk) save()
      }}
    >
      <h3 className="page-title">{t('語音朗讀')}</h3>
      <p className="hint">
        {t('開啟後，聊天頁的 assistant 回覆多一顆朗讀鈕，輸入框旁多一顆「語音對話」：說完自動送出、回覆自動念出、念完再聽下一句。用 OpenAI TTS，按字數計費；同一則只會產生一次，超過 {n} 字只念前面。預設關閉。', { n: settings.max_chars })}
      </p>
      {settings.available ? null : (
        <p className="hint err" data-testid="voice-output-unavailable">
          {settings.unavailable_reason ?? t('OpenAI API 還不能用')}
        </p>
      )}
      <label className="claude-api-switch">
        <input type="checkbox" data-testid="voice-output-enabled" checked={enabled} onChange={(e) => setEnabled(e.target.checked)} />
        <span>{t('啟用語音朗讀與語音對話')}</span>
      </label>
      <label className="field">
        <span>{t('聲音')}</span>
        <select data-testid="voice-output-voice" value={voice} onChange={(e) => setVoice(e.target.value)}>
          {settings.voices.map((v) => (
            <option key={v} value={v}>
              {v}
            </option>
          ))}
        </select>
      </label>
      <label className="field">
        <span>{t('模型')}</span>
        <select data-testid="voice-output-model" value={model} onChange={(e) => setModel(e.target.value)}>
          {settings.models.map((m) => (
            <option key={m} value={m}>
              {m}
            </option>
          ))}
        </select>
      </label>
      <label className="field">
        <span>{t('語速（{min}～{max}）', { min: settings.min_speed, max: settings.max_speed })}</span>
        <input type="number" data-testid="voice-output-speed" step="0.05" min={settings.min_speed} max={settings.max_speed} value={speed} onChange={(e) => setSpeed(e.target.value)} />
      </label>
      <div className="form-actions">
        {note ? <span className={note.ok ? 'claude-api-note ok' : 'claude-api-note err'} role="status">{note.text}</span> : null}
        <button type="submit" className="btn primary" data-testid="voice-output-save" disabled={busy || !dirty || !speedOk}>
          {t('儲存')}
        </button>
      </div>
    </form>
  )
}
