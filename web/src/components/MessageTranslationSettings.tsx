import { useEffect, useState } from 'react'
import {
  fetchClaudeApiSettings,
  saveClaudeApiSettings,
  type ClaudeApiSettings,
  type ClaudeApiUsePatch,
} from '../api/claudeApi'
import { useT } from '../lib/i18n'
import { ClaudeApiUseFieldset } from './ClaudeApiUseFieldset'
import { isTranslationUseGroup, isUseDirty } from './claudeApiUse'
import './claudeApiPanel.css'

export function MessageTranslationSettings({ onOpenOpenAi, onOpenGemini }: { onOpenOpenAi?: () => void; onOpenGemini?: () => void } = {}) {
  const t = useT()
  const [settings, setSettings] = useState<ClaudeApiSettings | null | undefined>(undefined)
  const [drafts, setDrafts] = useState<Record<string, ClaudeApiUsePatch>>({})
  const [busy, setBusy] = useState(false)
  const [note, setNote] = useState<{ ok: boolean; text: string } | null>(null)

  const adopt = (s: ClaudeApiSettings) => {
    setSettings(s)
    setDrafts({})
  }

  useEffect(() => {
    let alive = true
    void fetchClaudeApiSettings()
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
      <p className="hint" data-testid="message-translation-unsupported">
        {t('翻譯設定需要更新 daemon。')}
      </p>
    )
  }

  const patchUse = (id: string, p: ClaudeApiUsePatch) => setDrafts((cur) => ({ ...cur, [id]: { ...cur[id], ...p } }))
  const translationGroups = settings.groups.filter(isTranslationUseGroup)
  const dirtyUses = translationGroups.filter((u) => isUseDirty(drafts[u.id] ?? {}, u))
  const dirty = dirtyUses.length > 0
  const willHaveKey = settings.key_present

  const save = () => {
    setBusy(true)
    setNote(null)
    const uses: Record<string, ClaudeApiUsePatch> = {}
    for (const u of dirtyUses) uses[u.id] = drafts[u.id] ?? {}
    void saveClaudeApiSettings(settings.groupsApi ? { groups: uses } : { uses })
      .then((r) => {
        if (r.ok) {
          adopt(r.settings)
          setNote({ ok: true, text: t('已儲存，立即生效。') })
        } else {
          setNote({ ok: false, text: t('儲存失敗：{message}', { message: r.message }) })
        }
      })
      .catch((e: unknown) => setNote({ ok: false, text: t('儲存失敗：{message}', { message: e instanceof Error ? e.message : String(e) }) }))
      .finally(() => setBusy(false))
  }

  return (
    <form
      className="form claude-api-panel message-translation-settings"
      data-testid="message-translation-settings"
      onSubmit={(e) => {
        e.preventDefault()
        if (!busy && dirty) save()
      }}
    >
      <p className="hint">
        {t('對話訊息與更新框的翻譯：可改用 Claude、OpenAI 或 Gemini 供應商（各家都先在對應 API 分頁啟用並填入金鑰）。')}
      </p>
      <div className="claude-api-uses">
        {translationGroups.map((u) => (
          <ClaudeApiUseFieldset
            key={u.id}
            settings={settings}
            u={u}
            draft={drafts[u.id] ?? {}}
            willHaveKey={willHaveKey}
            masterEnabled={settings.enabled}
            onPatch={patchUse}
            onOpenOpenAi={onOpenOpenAi}
            onOpenGemini={onOpenGemini}
          />
        ))}
      </div>
      <div className="form-actions">
        {note ? <span className={note.ok ? 'claude-api-note ok' : 'claude-api-note err'} role="status">{note.text}</span> : null}
        <button type="submit" className="btn primary" data-testid="message-translation-save" disabled={busy || !dirty}>
          {t('儲存')}
        </button>
      </div>
    </form>
  )
}
