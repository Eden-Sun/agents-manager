import type { Candidate } from '../api/executorRules'
import { useT } from '../lib/i18n'
import { USE_LABELS } from './pickRulesModel'

export function PickCandidates({ list, dropText }: { list: Candidate[]; dropText: (code: string) => string }) {
  const t = useT()
  if (list.length === 0) return <p className="hint">{t('沒有可挑的成員。')}</p>
  return (
    <ol className="pick-candidates">
      {list.map((c) => (
        <li key={c.bot_id} className={c.drop ? 'dropped' : undefined}>
          <b>{c.name || c.bot_id}</b>
          <span>{c.model}</span>
          {c.drop ? (
            <span className="pick-badge">{dropText(c.drop)}</span>
          ) : (
            <span className="pick-badge">{c.near_reset ? t('快重置，優先') : t.tr(USE_LABELS[(c.class || 'normal') as keyof typeof USE_LABELS] ?? USE_LABELS.normal)}</span>
          )}
          <span>{c.left_pct == null ? t('額度讀數未知') : t('剩 {pct}%', { pct: Math.round(c.left_pct) })}</span>
        </li>
      ))}
    </ol>
  )
}
