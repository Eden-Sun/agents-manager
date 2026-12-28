import { useEffect, useState } from 'react'
import { deleteRule, saveRule, type RuleFields, type RuleUse } from '../api/executorRules'
import { useT } from '../lib/i18n'
import { USE_LABELS, compileErrorText, missingModels, poolText, type RuleCardData } from './pickRulesModel'

const toNumber = (v: string, max: number) => Math.min(max, Math.max(0, Math.floor(Number(v) || 0)))

export function PickRuleCard({ card, canConvert, onSaved }: { card: RuleCardData; canConvert: boolean; onSaved: () => Promise<void> }) {
  const t = useT()
  const { target, account, rule } = card
  const fields: RuleFields = rule?.fields ?? {}
  const saved = rule?.text ?? ''
  const [text, setText] = useState(saved)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  useEffect(() => setText(saved), [saved])

  const run = async (work: () => Promise<string | null>) => {
    setBusy(true)
    setError(null)
    try {
      const problem = await work()
      await onSaved()
      setError(problem)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      setBusy(false)
    }
  }
  const put = (patch: { text?: string; fields?: RuleFields; reset_edits?: boolean }) =>
    run(async () => {
      const { compile } = await saveRule({ ...target, ...patch })
      return compile.error && compile.error !== 'disabled' ? t('沒有轉換成功：{reason}。原本的欄位保留不變。', { reason: compileErrorText(compile.error) }) : null
    })
  const setField = (patch: Partial<RuleFields>) => void put({ fields: { ...fields, ...patch } })
  const near = fields.near_reset
  const unchanged = text.trim() === saved
  const retry = !!rule && !rule.compiled && unchanged && canConvert
  const models = account?.models ?? []
  const preferOptions = [...new Set([...models, ...(fields.prefer_model ? [fields.prefer_model] : [])])]
  const denyOptions = [...new Set([...models, ...(fields.deny_models ?? [])])]
  const missing = missingModels(fields, models)
  const title = [account?.kind ?? target.key, account?.identity, account && account.host !== 'local' ? account.host : null].filter(Boolean).join(' · ')

  return (
    <article className="pick-card" data-testid="pick-card" data-target={`${target.key}|${target.pool}|${target.model ?? ''}`}>
      <header>
        <h3>{title}</h3>
        <span className="pick-pool">{[poolText(target.pool), target.model].filter(Boolean).join(' · ')}</span>
        <span className="pick-quota">
          {account?.left_pct == null ? t('額度讀數未知') : t('剩 {pct}%', { pct: Math.round(account.left_pct) })}
          {account?.hours_to_reset == null ? '' : ` · ${t('{h} 小時後重置', { h: Math.round(account.hours_to_reset * 10) / 10 })}`}
        </span>
      </header>
      <textarea
        aria-label={t('這個帳號怎麼用')}
        placeholder={t('用自己的話寫，例如：少用，我只看額度')}
        rows={2}
        maxLength={2000}
        value={text}
        onChange={(e) => setText(e.target.value)}
      />
      <div className="pick-actions">
        {rule && !rule.compiled && <span className="pick-badge warn" data-testid="pick-uncompiled">{t('未轉換')}</span>}
        <span className="pick-spacer" />
        {rule && (
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void run(async () => (await deleteRule(target), null))}>
            {t('清除規則')}
          </button>
        )}
        <button type="button" className="btn btn-sm primary" disabled={busy || (unchanged && !retry)} onClick={() => void put({ text })}>
          {busy ? t('儲存中…') : retry ? t('重試轉換') : t('儲存')}
        </button>
      </div>
      {error && <p className="pick-error" role="alert">{error}</p>}
      {(fields.not_understood?.length ?? 0) > 0 && (
        <p className="pick-warn" data-testid="pick-not-understood">
          {t('沒看懂、不會套用：')}
          {fields.not_understood?.join('、')}
        </p>
      )}
      <fieldset className="pick-chips" disabled={busy}>
        <legend>{t('實際套用的欄位（可直接改）')}</legend>
        <div className="pick-row" role="group" aria-label={t('用法')}>
          {(Object.keys(USE_LABELS) as RuleUse[]).map((use) => (
            <button type="button" key={use} className="pick-chip" aria-pressed={(fields.use || 'normal') === use} onClick={() => setField({ use })}>
              {t.tr(USE_LABELS[use])}
            </button>
          ))}
        </div>
        <div className="pick-row">
          <label className="pick-chip">
            <span>{t('保留 %')}</span>
            <input type="number" min={0} max={100} defaultValue={fields.reserve_pct ?? 0} key={`r${fields.reserve_pct ?? 0}`} onBlur={(e) => toNumber(e.target.value, 100) !== (fields.reserve_pct ?? 0) && setField({ reserve_pct: toNumber(e.target.value, 100) })} />
          </label>
          <label className="pick-chip">
            <span>{t('重置前幾小時優先')}</span>
            <input type="number" min={0} max={168} defaultValue={near?.hours ?? 0} key={`h${near?.hours ?? 0}`} onBlur={(e) => {
              const hours = toNumber(e.target.value, 168)
              if (hours !== (near?.hours ?? 0)) setField({ near_reset: hours ? { ...near, hours } : null })
            }} />
          </label>
          {near && (
            <label className="pick-chip">
              <span>{t('至少剩 %')}</span>
              <input type="number" min={0} max={100} defaultValue={near.min_left_pct ?? 0} key={`m${near.min_left_pct ?? 0}`} onBlur={(e) => toNumber(e.target.value, 100) !== (near.min_left_pct ?? 0) && setField({ near_reset: { ...near, min_left_pct: toNumber(e.target.value, 100) } })} />
            </label>
          )}
          <button type="button" className="pick-chip" aria-pressed={!!fields.small_tasks_only} onClick={() => setField({ small_tasks_only: !fields.small_tasks_only })}>
            {t('只接小任務')}
          </button>
        </div>
        {preferOptions.length > 0 && (
          <label className="pick-chip">
            <span>{t('優先模型')}</span>
            <select value={fields.prefer_model ?? ''} onChange={(e) => setField({ prefer_model: e.target.value })}>
              <option value="">{t('不指定')}</option>
              {preferOptions.map((m) => <option key={m} value={m}>{m}</option>)}
            </select>
          </label>
        )}
        {near?.model && (
          <button type="button" className="pick-chip" aria-label={t('取消「重置前只用 {model}」', { model: near.model })} onClick={() => setField({ near_reset: { ...near, model: undefined } })}>
            {t('重置前只用 {model}', { model: near.model })} ✕
          </button>
        )}
        {denyOptions.length > 0 && (
          <div className="pick-row" role="group" aria-label={t('不使用的模型')}>
            <span className="pick-label">{t('不使用的模型')}</span>
            {denyOptions.map((m) => {
              const denied = fields.deny_models?.includes(m) ?? false
              return (
                <button type="button" key={m} className="pick-chip" aria-pressed={denied} onClick={() => setField({ deny_models: denied ? fields.deny_models?.filter((x) => x !== m) : [...(fields.deny_models ?? []), m] })}>
                  {m}
                </button>
              )
            })}
          </div>
        )}
      </fieldset>
      {missing.length > 0 && (
        <p className="pick-warn" data-testid="pick-missing-model">
          {t('這個帳號沒有使用 {model} 的成員，這項設定目前不會生效。', { model: missing.join('、') })}
        </p>
      )}
      {(rule?.edited.length ?? 0) > 0 && (
        <p className="hint">
          {t('手動改過的欄位重新轉換時會保留。')}{' '}
          <button type="button" className="btn btn-sm" disabled={busy} onClick={() => void put({ reset_edits: true })}>
            {t('改回照文字')}
          </button>
        </p>
      )}
    </article>
  )
}
