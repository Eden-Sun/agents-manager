import { useState } from 'react'
import { inFlightTurn, useStore } from '../store/store'
import { useAgyWaiting } from '../hooks/useAgyWaiting'
import { useT } from '../lib/i18n'
import {
  backgroundAge,
  backgroundDetail,
  backgroundJobs,
  backgroundLabel,
  backgroundShortLabel,
  backgroundStuck,
  backgroundStuckDetail,
  backgroundStuckLabel,
  backgroundTaskLines,
  cronLabel,
} from '../lib/backgroundJobs'
import './backgroundJobs.css'

function useBackground(botId: string): { n: number; kind: string; age: string | null; stuck: boolean; turnOpen: boolean } {
  const n = useStore((s) => backgroundJobs(s.runs[botId]))
  const kind = useStore((s) => s.bots.find((b) => b.id === botId)?.kind ?? 'claude')
  const age = useStore((s) => backgroundAge(s.runs[botId]))
  const stuck = useStore((s) => backgroundStuck(s.runs[botId]))
  const turnOpen = useStore((s) => s.runs[botId]?.agy_waiting != null && inFlightTurn(s, botId) !== null)
  return { n, kind, age, stuck, turnOpen }
}

export function BackgroundJobsBadge({
  botId,
  variant,
  fallback = null,
}: {
  botId: string
  variant: 'state' | 'mini'
  fallback?: React.ReactNode
}) {
  const t = useT()
  const { n, kind, age, stuck, turnOpen } = useBackground(botId)
  if (n === 0) return <>{fallback}</>
  const ageT = age ? t('已持續 {age}。', { age }) : ''
  const title = stuck && turnOpen ? backgroundStuckDetail(age ?? t('超過 1 小時'), true) : backgroundDetail(kind, n, turnOpen) + ageT
  const label = stuck ? backgroundStuckLabel(n) : backgroundLabel(n)
  if (variant === 'mini') {
    return (
      <span className={`bg-jobs-mini${stuck ? ' bg-jobs-stuck' : ''}`} title={title} aria-label={label}>
        <span className="bg-jobs-dot" aria-hidden="true" />
        {n}
      </span>
    )
  }
  return (
    <span className={`bot-state bg-jobs-state${stuck ? ' bg-jobs-stuck' : ''}`} title={t('{label}：{title}', { label, title })}>
      <span className="bg-jobs-dot" aria-hidden="true" />
      {backgroundShortLabel(n)}
    </span>
  )
}

export function BackgroundJobsBar({ botId }: { botId: string }) {
  const t = useT()
  const { n, kind, age, stuck, turnOpen } = useBackground(botId)
  const lines = useStore((s) => backgroundTaskLines(s.runs[botId]).join('\n'))
  const cron = useStore((s) => cronLabel(s.runs[botId]))
  const [open, setOpen] = useState(false)
  const inBubble = useAgyWaiting(botId) !== null
  if (n === 0) return null
  const ageT = age ? t('已持續 {age}。', { age }) : ''
  const detail = stuck ? backgroundStuckDetail(age ?? t('超過 1 小時'), turnOpen) : backgroundDetail(kind, n, turnOpen) + ageT
  return (
    <div className={`bg-jobs-bar${inBubble ? ' bg-jobs-in-bubble' : ''}${stuck ? ' bg-jobs-stuck' : ''}${open ? ' open' : ''}`} role="status">
      <button type="button" className="bg-jobs-summary" aria-expanded={open} title={detail} onClick={() => setOpen((v) => !v)}>
        <span className="bg-jobs-dot" aria-hidden="true" />
        <strong>{stuck ? backgroundStuckLabel(n) : backgroundLabel(n)}</strong>
        {age && <span className="bg-jobs-age">{age}</span>}
        {lines && <span className="bg-jobs-tasks">{lines.split('\n').join(' · ')}</span>}
      </button>
      <span className="bg-jobs-detail">
        {detail}
        {cron ? ` ${cron}` : ''}
      </span>
    </div>
  )
}
