import { useT } from '../lib/i18n'
import './queuedNoticeBell.css'

export function QueuedNoticeBell({ sentence, count, open, panelId, onToggle }: { sentence: string; count: number; open: boolean; panelId: string; onToggle: () => void }) {
  return (
    <button
      type="button"
      className="queued-bell"
      aria-expanded={open}
      aria-controls={open ? panelId : undefined}
      aria-label={sentence}
      title={sentence}
      onClick={onToggle}
    >
      <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <path d="M18 8a6 6 0 0 0-12 0c0 7-3 9-3 9h18s-3-2-3-9" />
        <path d="M13.7 21a2 2 0 0 1-3.4 0" />
      </svg>
      <span className="queued-bell-n" aria-hidden="true">{count > 99 ? '99+' : count}</span>
    </button>
  )
}

export function QueuedNoticeList({ notices, busyTurn, onWithdraw }: { notices: { turnId: string; lane: string; text: string }[]; busyTurn: string | null; onWithdraw: (turnId: string) => void }) {
  const t = useT()
  return (
    <div className="composer-queued-notice-list">
      {notices.map((notice) => (
        <div className="composer-queued-notice-item" key={notice.turnId}>
          <span className="composer-queued-notice-text" title={notice.text}>
            {notice.lane === 'relay' ? t('其他 bot：') : t('通知：')}
            {notice.text}
          </span>
          {notice.lane === 'relay' ? (
            <button
              type="button"
              className="mini-btn"
              disabled={busyTurn === notice.turnId}
              title={t('撤回這則排隊中的通知')}
              onClick={() => onWithdraw(notice.turnId)}
            >
              {busyTurn === notice.turnId ? t('撤回中…') : t('撤回')}
            </button>
          ) : null}
        </div>
      ))}
    </div>
  )
}
