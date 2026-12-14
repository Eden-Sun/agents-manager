import type { ClaudeApiGroup, ClaudeApiSettings, ClaudeApiUsePatch } from '../api/claudeApi'
import { msg, useT } from '../lib/i18n'

export const USE_LABELS: Record<string, string> = {
  schedule_outcome: msg('排程結果分類'),
  changelog_impact: msg('changelog 影響分析'),
  changelog_impact_alt: msg('影響分析 changelog'),
  upstream_triage: msg('上游新版分診'),
  chat_translate: msg('對話訊息翻譯'),
  changelog_translate: msg('更新框翻譯'),
}

export function isUseDirty(draft: ClaudeApiUsePatch, saved: ClaudeApiGroup): boolean {
  return (
    (draft.enabled ?? saved.enabled) !== saved.enabled ||
    (draft.model ?? saved.model) !== saved.model ||
    (draft.effort ?? saved.effort) !== saved.effort ||
    (draft.max_per_hour ?? saved.max_per_hour) !== saved.max_per_hour ||
    (draft.auto ?? saved.auto) !== saved.auto ||
    (draft.provider ?? saved.provider ?? 'anthropic') !== (saved.provider ?? 'anthropic') ||
    (draft.retry_model ?? saved.retry_model ?? '') !== (saved.retry_model ?? '')
  )
}

export function isTranslationUseGroup(u: ClaudeApiGroup): boolean {
  return u.id === 'translate' || u.uses.includes('message_translate') || u.uses.includes('chat_translate') || u.uses.includes('changelog_translate')
}

export function ClaudeApiUseFieldset({
  settings,
  u,
  draft: d,
  willHaveKey,
  masterEnabled,
  onPatch,
  onOpenOpenAi,
  onOpenGemini,
}: {
  settings: ClaudeApiSettings
  u: ClaudeApiGroup
  draft: ClaudeApiUsePatch
  willHaveKey: boolean
  masterEnabled: boolean
  onPatch: (id: string, p: ClaudeApiUsePatch) => void
  onOpenOpenAi?: () => void
  onOpenGemini?: () => void
}) {
  const t = useT()
  const patchUse = (id: string, p: ClaudeApiUsePatch) => onPatch(id, p)
  const on = d.enabled ?? u.enabled
  const model = d.model ?? u.model
  const effort = d.effort ?? u.effort
  const perHour = d.max_per_hour ?? u.max_per_hour
  const retryModel = d.retry_model ?? u.retry_model ?? ''
  const openai = u.openai_allowed ? settings.openai ?? null : null
  const gemini = u.gemini_allowed ? settings.gemini ?? null : null
  const provider = d.provider ?? u.provider ?? 'anthropic'
  const onOpenAi = openai !== null && provider === 'openai'
  const onGemini = gemini !== null && provider === 'gemini'
  const modelOptions = (current: string) => (settings.models.includes(current) ? settings.models : [...settings.models, current])
  const models = onOpenAi ? (openai.models.includes(model) ? openai.models : [...openai.models, model]) : onGemini ? (gemini.models.includes(model) ? gemini.models : [...gemini.models, model]) : modelOptions(model)
  const efforts = onOpenAi ? openai.efforts : onGemini ? gemini.efforts : settings.efforts
  const defaultModel = onOpenAi ? openai.models[0] : onGemini ? gemini.models[0] : u.default_model
  const switchProvider = (next: string) =>
    patchUse(u.id, next === 'openai' && openai !== null
      ? { provider: 'openai', model: openai.models[0] ?? '', effort: 'low' }
      : next === 'gemini' && gemini !== null
        ? { provider: 'gemini', model: gemini.models[0] ?? '', effort: 'low' }
        : { provider: 'anthropic', model: u.default_model, effort: u.default_effort })
  return (
    <fieldset key={u.id} className="claude-api-use" data-use={u.id} disabled={!u.uses.includes('changelog_translate') && !masterEnabled}>
      <legend>{t.tr(USE_LABELS[u.id] ?? u.label)}</legend>
      {u.uses.length > 1 ? <span className="hint">{t('含：{names}', { names: u.uses.map((id) => t.tr(USE_LABELS[id] ?? settings.uses.find((x) => x.id === id)?.label ?? id)).join(t('、')) })}</span> : null}
      <label className="claude-api-switch">
        <input type="checkbox" checked={on} disabled={!willHaveKey && !on} onChange={(e) => patchUse(u.id, { enabled: e.target.checked })} />
        <span>{t('啟用')}</span>
      </label>
      {u.auto !== null ? (
        <label className="claude-api-switch" data-testid={`claude-api-auto-${u.id}`}>
          <input type="checkbox" checked={d.auto ?? u.auto} onChange={(e) => patchUse(u.id, { auto: e.target.checked })} />
          <span>{t('自動翻譯英文訊息（只翻新到的與對話最後 10 則，每則一次；各裝置共用）')}</span>
        </label>
      ) : null}
      <div className="claude-api-use-fields">
        {openai !== null || gemini !== null ? (
          <label className="field" data-testid={`claude-api-provider-${u.id}`}>
            <span>{t('供應商')}</span>
            <select value={provider} onChange={(e) => switchProvider(e.target.value)}>
              <option value="anthropic">Claude</option>
              {openai !== null ? (
                <option value="openai" disabled={!openai.available && provider !== 'openai'}>
                  OpenAI
                  {openai.available ? '' : t('（未啟用）')}
                </option>
              ) : null}
              {gemini !== null ? (
                <option value="gemini" disabled={!gemini.available && provider !== 'gemini'}>
                  Gemini
                  {gemini.available ? '' : t('（未啟用）')}
                </option>
              ) : null}
            </select>
            {openai !== null && !openai.available ? (
              <span className="hint" data-testid={`claude-api-provider-hint-${u.id}`}>
                {openai.unavailable_reason ?? t('OpenAI 未啟用或未設定金鑰')}
              </span>
            ) : null}
            {gemini !== null && !gemini.available ? (
              <span className="hint" data-testid={`claude-api-gemini-hint-${u.id}`}>
                {gemini.unavailable_reason ?? t('Gemini 未啟用或未設定金鑰')}
              </span>
            ) : null}
            {onOpenAi ? <span className="hint">{t('只有對話訊息翻譯改用 OpenAI；更新框翻譯仍用 Claude。')}</span> : null}
            {onGemini ? <span className="hint">{t('只有對話訊息翻譯改用 Gemini；更新框翻譯仍用 Claude。')}</span> : null}
            {onOpenOpenAi ? (
              <button type="button" className="btn" data-testid={`claude-api-open-openai-${u.id}`} onClick={onOpenOpenAi}>
                {t('OpenAI API 設定（啟用、金鑰、上限、帳本）→')}
              </button>
            ) : null}
            {onOpenGemini ? (
              <button type="button" className="btn" data-testid={`claude-api-open-gemini-${u.id}`} onClick={onOpenGemini}>
                {t('Gemini API 設定（啟用、金鑰、本月花費）→')}
              </button>
            ) : null}
          </label>
        ) : null}
        <label className="field">
          <span>{t('模型')}</span>
          <select value={model} onChange={(e) => patchUse(u.id, { model: e.target.value })}>
            {models.map((m) => (
              <option key={m} value={m}>
                {m}
                {m === defaultModel ? t('（預設）') : ''}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span>{t('思考強度')}</span>
          <select value={effort} onChange={(e) => patchUse(u.id, { effort: e.target.value })}>
            {efforts.map((x) => (
              <option key={x} value={x}>
                {x}
              </option>
            ))}
          </select>
        </label>
        <label className="field">
          <span>{t('每小時上限')}</span>
          <input
            type="number"
            min={0}
            max={1000}
            value={perHour}
            onChange={(e) => {
              const n = Number.parseInt(e.target.value, 10)
              if (Number.isFinite(n)) patchUse(u.id, { max_per_hour: n })
            }}
          />
          <span className="hint" data-testid={`claude-api-limit-hint-${u.id}`}>
            {perHour === 0 ? t('不限') : t('0 ＝ 不限（每小時送出次數不設上限）')}
          </span>
        </label>
        <label className="field" data-testid={`claude-api-retry-${u.id}`}>
          <span>{t('品質沒過時的重試模型')}</span>
          <select value={retryModel} onChange={(e) => patchUse(u.id, { retry_model: e.target.value })}>
            <option value="">{t('不升級（同模型再試）')}</option>
            {settings.models.map((m) => (
              <option key={m} value={m}>{m}</option>
            ))}
            {openai !== null && u.openai_allowed ? openai.models.map((m) => (
              <option key={m} value={m} disabled={!openai.available}>
                {m}{openai.available ? '' : t('（未啟用）')}
              </option>
            )) : null}
            {gemini !== null && u.gemini_allowed ? gemini.models.map((m) => (
              <option key={m} value={m} disabled={!gemini.available}>
                {m}{gemini.available ? '' : t('（未啟用）')}
              </option>
            )) : null}
          </select>
          {openai !== null && u.openai_allowed && !openai.available ? (
            <span className="hint" data-testid={`claude-api-retry-hint-${u.id}`}>{openai.unavailable_reason ?? t('OpenAI 未啟用或未設定金鑰')}</span>
          ) : null}
          {gemini !== null && u.gemini_allowed && !gemini.available ? (
            <span className="hint" data-testid={`claude-api-retry-gemini-hint-${u.id}`}>{gemini.unavailable_reason ?? t('Gemini 未啟用或未設定金鑰')}</span>
          ) : null}
        </label>
      </div>
      {u.uses.includes('changelog_translate') ? <span className="hint">{t('設定存在 [{section}]，不受總開關管。', { section: 'changelog_translate' })}</span> : null}
    </fieldset>
  )
}
