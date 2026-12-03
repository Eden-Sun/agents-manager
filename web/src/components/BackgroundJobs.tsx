import { useState, type ReactNode } from 'react'
import { inFlightTurn, useStore } from '../store/store'
import { useAgyWaiting } from '../hooks/useAgyWaiting'
import { agyWaitingLabel } from '../lib/agyWaiting'
import { useT } from '../lib/i18n'
import { fmtDateTime } from '../lib/userTime'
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
import { BotRecheckAction } from './BotRecheckStatus'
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

export function BackgroundJobsBar({ botId, action }: { botId: string; action?: ReactNode }) {
  const t = useT()
  const { n, kind, age, stuck, turnOpen } = useBackground(botId)
  const lines = useStore((s) => backgroundTaskLines(s.runs[botId]).join('\n'))
  const cron = useStore((s) => cronLabel(s.runs[botId]))
  const waiting = useAgyWaiting(botId)
  const queued = useStore((s) => Object.values(s.turns[botId] ?? {}).filter((turn) => turn.status === 'queued').length)
  const setRightTab = useStore((s) => s.setRightTab)
  const [open, setOpen] = useState(false)
  if (n === 0 && !waiting) return null
  const ageT = age ? t('已持續 {age}。', { age }) : ''
  const detail = waiting
    ? waiting.held ??
      (!waiting.insertable
        ? t('等 agy 收下排隊的訊息')
        : stuck
          ? t('可能卡住：傳訊息請 agy 取消，或到終端處理')
          : t('可以直接傳訊息補充'))
    : stuck
      ? backgroundStuckDetail(age ?? t('超過 1 小時'), turnOpen)
      : backgroundDetail(kind, n, turnOpen) + ageT
  const title = waiting ? agyWaitingLabel(waiting.tasks, queued) : stuck ? backgroundStuckLabel(n) : backgroundLabel(n)
  return (
    <div className={`bg-jobs-bar${stuck ? ' bg-jobs-stuck' : ''}${open ? ' open' : ''}`} role="status">
      <button type="button" className="bg-jobs-summary" aria-expanded={open} title={detail} onClick={() => setOpen((v) => !v)}>
        <span className="bg-jobs-dot" aria-hidden="true" />
        <strong>{title}</strong>
        {age && <span className="bg-jobs-age">{age}</span>}
        {waiting && waiting.reportedAt !== null ? (
          <span className="bg-jobs-stale">
            {t('上次回報 {time}', { time: fmtDateTime(waiting.reportedAt, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }) })}
          </span>
        ) : null}
        {lines && <span className="bg-jobs-tasks">{lines.split('\n').join(' · ')}</span>}
      </button>
      <span className="bg-jobs-detail">
        {detail}
        {cron ? ` ${cron}` : ''}
      </span>
      {waiting ? (
        <span className="bg-jobs-actions">
          <button type="button" className="mini-btn" onClick={() => setRightTab('terminal')}>
            {t('查看終端')}
          </button>
          <span className="live-actions">
            <BotRecheckAction botId={botId} />
            {action ?? null}
          </span>
        </span>
      ) : null}
    </div>
  )
}
