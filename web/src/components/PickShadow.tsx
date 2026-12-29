import { useCallback, useEffect, useState } from 'react'
import { fetchShadow, markShadow, type RuleMark, type RuleShadow } from '../api/executorRules'
import { msg, useT } from '../lib/i18n'
import { candidateName, dropText } from './pickRulesModel'
import { PickCandidates } from './PickCandidates'

const MARKS = [
  ['actual', msg('實際對')],
  ['rule', msg('規則對')],
  ['neither', msg('都不對')],
] as const

export function PickShadow() {
  const t = useT()
  const [data, setData] = useState<RuleShadow | null>(null)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(async () => {
    try {
      setData(await fetchShadow())
      setError(null)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }, [])
  useEffect(() => void load(), [load])

  const mark = async (id: number, value: RuleMark) => {
    try {
      await markShadow(id, value)
      await load()
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    }
  }

  if (error) return <p className="pick-error" role="alert">{error} <button type="button" className="btn btn-sm" onClick={() => void load()}>{t('重試')}</button></p>
  if (!data) return <p className="hint">{t('讀取中…')}</p>
  const s = data.summary
  return (
    <div className="pick-shadow">
      <p data-testid="pick-summary">
        {t('共 {total} 次，規則和實際相同 {agree} 次。已標記 {marked} 次：規則對 {rule}、實際對 {actual}、都不對 {neither}。', {
          total: s.total, agree: s.agree, marked: s.marked, rule: s.rule_right, actual: s.actual_right, neither: s.neither_right,
        })}
      </p>
      {data.rows.length === 0 && <p className="hint">{t('還沒有紀錄。派工時挑人，這裡就會多一筆。')}</p>}
      {data.rows.map((row) => (
        <article className="pick-card" key={row.id} data-testid="pick-row">
          <header>
            <h3>{new Date(row.at).toLocaleString()}</h3>
            <span className="pick-pool">{row.target.startsWith('for:') ? t('管理者查人選') : t('自動派工')}</span>
            <span className={`pick-badge${row.actual_bot_id && row.actual_bot_id === row.rule_bot_id ? '' : ' warn'}`}>
              {!row.actual_bot_id && !row.rule_bot_id ? t('沒有人可派') : row.actual_bot_id === row.rule_bot_id ? t('相同') : t('不同')}
            </span>
          </header>
          <p className="pick-choice">
            <span>{row.target.startsWith('for:') ? t('今天清單第一位：{name}', { name: candidateName(row.candidates, row.actual_bot_id) }) : t('實際：{name}', { name: candidateName(row.candidates, row.actual_bot_id) })}</span>
            <span>{t('規則：{name}', { name: candidateName(row.candidates, row.rule_bot_id) })}</span>
            {row.idle_alternative_bot_id && <span data-testid="pick-idle-alt">{t('規則選的不閒置，閒置的是：{name}', { name: candidateName(row.candidates, row.idle_alternative_bot_id) })}</span>}
            {row.order && <span className="pick-order-used">{t('排序：{order}', { order: row.order.join(' › ') })}</span>}
            {row.hard_rule_bot_id !== undefined && <span>{t('如果是難任務：{name}', { name: candidateName(row.candidates, row.hard_rule_bot_id) })}</span>}
          </p>
          <details>
            <summary>{t('候選與剔除原因')}</summary>
            <PickCandidates list={row.candidates} dropText={dropText} />
          </details>
          <div className="pick-row" role="group" aria-label={t('哪個對')}>
            {MARKS.map(([value, label]) => (
              <button type="button" key={value} className="pick-chip" aria-pressed={row.mark === value} onClick={() => void mark(row.id, row.mark === value ? '' : value)}>
                {t.tr(label)}
              </button>
            ))}
          </div>
        </article>
      ))}
    </div>
  )
}
