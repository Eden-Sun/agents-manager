import type { ReactNode } from 'react'
import { useAgyWaiting } from '../hooks/useAgyWaiting'
import { agyWaitingLabel } from '../lib/agyWaiting'
import { backgroundStuck } from '../lib/backgroundJobs'
import { useT } from '../lib/i18n'
import { fmtDateTime } from '../lib/userTime'
import { useStore } from '../store/store'
import './agyWaitingBubble.css'

export function AgyWaitingBubble({ botId, from, action }: { botId: string; from?: string; action?: ReactNode }) {
  const t = useT()
  const waiting = useAgyWaiting(botId)
  const queued = useStore((s) => Object.values(s.turns[botId] ?? {}).filter((turn) => turn.status === 'queued').length)
  const stuck = useStore((s) => backgroundStuck(s.runs[botId]))
  const setRightTab = useStore((s) => s.setRightTab)
  if (!waiting) return null
  const hint =
    waiting.held ??
    (!waiting.insertable
      ? t('等 agy 收下排隊的訊息')
      : stuck
        ? t('可能卡住：傳訊息請 agy 取消，或到終端處理')
        : t('可以直接傳訊息補充'))
  return (
    <article className="msg assistant live agy-waiting">
      <div className={`bubble agy-waiting-bubble${stuck ? ' stuck' : ''}`}>
        <span className="agy-waiting-dot" aria-hidden="true" />
        <span className="agy-waiting-text">
          <span role="status">{agyWaitingLabel(waiting.tasks, queued)}</span>
          {waiting.reportedAt !== null ? (
            <span className="agy-waiting-stale">
              {t('上次回報 {time}', { time: fmtDateTime(waiting.reportedAt, { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false }) })}
            </span>
          ) : null}
        </span>
        <button type="button" className="mini-btn" onClick={() => setRightTab('terminal')}>
          {t('查看終端')}
        </button>
      </div>
      <div className="msg-meta msg-meta-below">
        <div className="msg-meta-left">
          <span className="kind-mark agy" aria-hidden="true" />
          {from ? <span className="msg-from">{from}</span> : null}
          <span className="live-activity">{hint}</span>
        </div>
        {action ?? null}
      </div>
    </article>
  )
}
