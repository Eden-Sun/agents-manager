import { useCallback, useEffect, useState } from 'react'
import { fetchPreview, fetchRules, type RulePreview, type RulesView } from '../api/executorRules'
import { useT } from '../lib/i18n'
import { EnvSubTabs } from './EnvSubTabs'
import { PickCandidates } from './PickCandidates'
import { PickOrderEditor } from './PickOrderEditor'
import { PickRuleCard } from './PickRuleCard'
import { PickShadow } from './PickShadow'
import { dropText, ruleCards, targetId } from './pickRulesModel'
import './pickRules.css'

export function PickRulesPanel() {
  const t = useT()
  const [tab, setTab] = useState<'rules' | 'shadow'>('rules')
  const [view, setView] = useState<RulesView | null | undefined>(undefined)
  const [preview, setPreview] = useState<RulePreview | null>(null)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(async () => {
    try {
      setView(await fetchRules())
      setError(null)
      setPreview(null)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [])
  useEffect(() => void load(), [load])

  const order = async () => {
    try {
      setPreview(await fetchPreview())
      setError(null)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  const orderSaved = async () => {
    const showing = preview !== null
    await load()
    if (showing) await order()
  }

  const rules = () => {
    if (view === undefined) return error ? null : <p className="hint">{t('讀取中…')}</p>
    if (view === null) return <p className="hint">{t('伺服器還沒有這個功能（需要更新）。')}</p>
    const cards = ruleCards(view.accounts, view.rules)
    const effective = view.order_effective
    const names = view.order_names
    return (
      <>
        {!view.compiler.enabled && <p className="pick-warn">{t('文字轉欄位目前沒有開（Claude API 的「挑人規則轉換」用途）。文字仍會儲存，欄位可以直接改。')}</p>}
        {Array.isArray(effective) && Array.isArray(names) && <PickOrderEditor order={effective} names={names} sentenceOn={view.compiler.enabled} onSaved={orderSaved} />}
        {cards.length === 0 && <p className="hint">{t('還沒有可設定的帳號。專案裡有成員之後會列在這裡。')}</p>}
        <div className="pick-cards">
          {cards.map((card) => <PickRuleCard key={targetId(card.target)} card={card} canConvert={view.compiler.enabled} onSaved={load} />)}
        </div>
        <button type="button" className="btn" data-testid="pick-preview" onClick={() => void order()}>{t('看看目前會怎麼排')}</button>
        {preview && (
          <div className="pick-preview">
            <section><h3>{t('小任務')}</h3><PickCandidates list={preview.small} dropText={dropText} /></section>
            <section><h3>{t('難任務')}</h3><PickCandidates list={preview.hard} dropText={dropText} /></section>
          </div>
        )}
      </>
    )
  }

  return (
    <div className="pick-panel">
      <p className="pick-trial">{t('已生效：「優先用」（bot:auto）、不使用的模型（bot:auto、bot:cluster）。其他欄位試跑。')}</p>
      {error && <p className="pick-error" role="alert">{error} <button type="button" className="btn btn-sm" onClick={() => void load()}>{t('重試')}</button></p>}
      <EnvSubTabs
        ariaLabel={t('挑人規則')}
        value={tab}
        onChange={setTab}
        items={[
          { id: 'rules', label: t('規則'), panelId: 'pick-panel-rules', content: rules() },
          { id: 'shadow', label: t('試跑紀錄'), panelId: 'pick-panel-shadow', content: tab === 'shadow' ? <PickShadow /> : null },
        ]}
      />
    </div>
  )
}
