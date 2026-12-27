import { useEffect, useState } from 'react'
import { fetchClaudeApiSettings } from '../api/claudeApi'
import { fetchGeminiApiSettings } from '../api/geminiApi'
import { fetchOpenAiApiSettings, saveOpenAiApiSettings, type OpenAiApiSettings as OpenAiSettings, type VoiceLanguage } from '../api/openaiApi'
import { useT } from '../lib/i18n'
import type { EnvTabId } from '../lib/envTabs'
import { MessageTranslationSettings } from './MessageTranslationSettings'
import { VoiceOutputSettings } from './VoiceOutputSettings'
import { MeetingSettings } from '../meeting/MeetingSettings'
import './claudeApiPanel.css'

interface ProviderStatus {
  enabled: boolean
  keyPresent: boolean
}

function ProviderStatusBar({ onJump }: { onJump: (tab: EnvTabId) => void }) {
  const t = useT()
  const [claude, setClaude] = useState<ProviderStatus | null | undefined>(undefined)
  const [openai, setOpenai] = useState<ProviderStatus | null | undefined>(undefined)
  const [gemini, setGemini] = useState<ProviderStatus | null | undefined>(undefined)

  useEffect(() => {
    let alive = true
    void fetchClaudeApiSettings()
      .then((s) => {
        if (alive) setClaude(s ? { enabled: s.enabled, keyPresent: s.key_present } : null)
      })
      .catch(() => {
        if (alive) setClaude(null)
      })
    void fetchOpenAiApiSettings()
      .then((s) => {
        if (alive) setOpenai(s ? { enabled: s.enabled, keyPresent: s.key_present } : null)
      })
      .catch(() => {
        if (alive) setOpenai(null)
      })
    void fetchGeminiApiSettings()
      .then((s) => {
        if (alive) setGemini(s ? { enabled: s.enabled, keyPresent: s.key_present } : null)
      })
      .catch(() => {
        if (alive) setGemini(null)
      })
    return () => {
      alive = false
    }
  }, [])

  const row = (name: string, tab: EnvTabId, st: ProviderStatus | null | undefined) => (
    <span className="voice-translate-provider" data-testid={`voice-translate-provider-${tab}`}>
      <strong>{name}</strong>{' '}
      {st === undefined ? t('讀取中…') : st === null ? t('需要更新 daemon') : st.enabled && st.keyPresent ? t('啟用中') : st.keyPresent ? t('已設定金鑰（未啟用）') : t('未設定')}
      {' '}
      <button type="button" className="btn" data-testid={`voice-translate-jump-${tab}`} onClick={() => onJump(tab)}>
        {t('設定 →')}
      </button>
    </span>
  )

  return (
    <div className="voice-translate-providers" data-testid="voice-translate-providers">
      <p className="hint">{t('各家 API 的啟用、金鑰與上限在對應分頁設定；這裡只顯示狀態並提供跳轉。')}</p>
      <div className="voice-translate-provider-row">
        {row('Claude', 'claude-api', claude)}
        {row('OpenAI', 'openai-api', openai)}
        {row('Gemini', 'gemini-api', gemini)}
      </div>
    </div>
  )
}

export function VoiceInputSettings() {
  const t = useT()
  const [settings, setSettings] = useState<OpenAiSettings | null | undefined>(undefined)
  const [voiceProvider, setVoiceProvider] = useState<'openai' | 'gemini'>('openai')
  const [voiceBackup, setVoiceBackup] = useState(true)
  const [language, setLanguage] = useState<VoiceLanguage>('zh-tw')
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null)

  const adopt = (s: OpenAiSettings) => {
    setSettings(s)
    setVoiceProvider(s.voice_input.provider)
    setVoiceBackup(s.voice_input.backup)
    setLanguage(s.voice_input.language)
  }

  useEffect(() => {
    let alive = true
    void fetchOpenAiApiSettings()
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
      <p className="hint" data-testid="voice-input-unsupported">
        {t('語音輸入設定需要更新 daemon。')}
      </p>
    )
  }

  const patch: NonNullable<Parameters<typeof saveOpenAiApiSettings>[0]['voice_input']> = {}
  if (voiceProvider !== settings.voice_input.provider) patch.provider = voiceProvider
  if (voiceBackup !== settings.voice_input.backup) patch.backup = voiceBackup
  if (language !== settings.voice_input.language) patch.language = language
  const dirty = Object.keys(patch).length > 0

  const save = () => {
    setBusy(true)
    setNote(null)
    void saveOpenAiApiSettings({ voice_input: patch })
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
      className="form claude-api-panel voice-input-settings"
      data-testid="voice-input-settings"
      onSubmit={(e) => {
        e.preventDefault()
        if (!busy && dirty) save()
      }}
    >
      <label className="field">
        <span>{t('語音輸入語言')}</span>
        <select data-testid="voice-input-language" value={language} onChange={(e) => setLanguage(e.target.value as VoiceLanguage)}>
          <option value="zh-tw">{t('繁體中文（可夾英文）')}</option>
          <option value="zh-cn">{t('簡體中文（可夾英文）')}</option>
          <option value="en">English</option>
          <option value="ja">{t('日文（可夾英文）')}</option>
          <option value="auto">{t('自動偵測')}</option>
        </select>
        <span className="hint">{t('告訴轉文字服務你說的語言；不會翻譯。下一次錄音起生效。')}</span>
      </label>
      <label className="field">
        <span>{t('語音轉文字主要供應商')}</span>
        <select data-testid="openai-api-voice-provider" value={voiceProvider} onChange={(e) => setVoiceProvider(e.target.value === 'gemini' ? 'gemini' : 'openai')}>
          <option value="openai">OpenAI</option>
          <option value="gemini">Gemini</option>
        </select>
        <span className="hint">{t('語音輸入先用這家轉文字。送 Gemini 前會依錄音格式處理：webm 轉 ogg、mp4（AAC，iPhone Safari 的錄音格式）包成 ADTS AAC。')}</span>
      </label>
      <label className="claude-api-switch">
        <input type="checkbox" data-testid="openai-api-voice-backup" checked={voiceBackup} onChange={(e) => setVoiceBackup(e.target.checked)} />
        <span>{t('主要供應商失敗（無額度、限流、5xx、連線失敗或逾時）時，自動改用另一家當備援')}</span>
      </label>
      {voiceBackup && voiceProvider === 'openai' && !settings.voice_input.gemini_available ? (
        <p className="hint" data-testid="openai-api-voice-gemini-hint">{t('Gemini 備援未就緒：到「Gemini API」設定啟用並填入 key 後才會生效。')}</p>
      ) : null}
      {voiceBackup && voiceProvider === 'gemini' && !settings.voice_input.openai_available ? (
        <p className="hint" data-testid="openai-api-voice-openai-hint">{t('OpenAI 備援未就緒：在「OpenAI API」分頁啟用並填入 key 後才會生效。')}</p>
      ) : null}
      <div className="form-actions">
        {note ? <span className={note.ok ? 'claude-api-note ok' : 'claude-api-note err'} role="status">{note.text}</span> : null}
        <button type="submit" className="btn primary" data-testid="openai-api-save" disabled={busy || !dirty}>
          {t('儲存')}
        </button>
      </div>
    </form>
  )
}

export function VoiceAndTranslatePanel({ onJump }: { onJump: (tab: EnvTabId) => void }) {
  const t = useT()
  return (
    <div className="voice-translate-panel" data-testid="voice-translate-panel">
      <ProviderStatusBar onJump={onJump} />
      <section data-testid="voice-translate-section-translation">
        <h3 className="page-title">{t('訊息翻譯')}</h3>
        <MessageTranslationSettings onOpenOpenAi={() => onJump('openai-api')} onOpenGemini={() => onJump('gemini-api')} />
      </section>
      <section data-testid="voice-translate-section-voice-input">
        <h3 className="page-title">{t('語音輸入')}</h3>
        <VoiceInputSettings />
      </section>
      <section data-testid="voice-translate-section-voice-output">
        <h3 className="page-title">{t('語音朗讀')}</h3>
        <VoiceOutputSettings />
      </section>
      <section data-testid="voice-translate-section-meeting">
        <h3 className="page-title">{t('加入會議')}</h3>
        <MeetingSettings />
      </section>
    </div>
  )
}
