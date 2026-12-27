import { useEffect } from 'react'
import { useT } from '../lib/i18n'
import { isImeEnter } from '../lib/ime'
import { meetingReasonMessage, meetingStateLabel } from './copy'
import { minimizeMeetingSheet, openMeetingSetup, useMeetingStore } from './store'
import { meetingHadJoined, type Meeting } from './types'

export function MeetingEndedCard({ meeting, botName }: { meeting: Meeting; botName: string }) {
  const t = useT()
  const captionsCount = useMeetingStore((s) => s.captions.length)
  const hadJoinedInSession = useMeetingStore((s) => s.hadJoined)

  const failed = meeting.state === 'failed'
  const hadJoined = meetingHadJoined(meeting, captionsCount, hadJoinedInSession)
  const title = failed ? (hadJoined ? t('會議中斷') : t('無法加入會議')) : meetingStateLabel(meeting.state, null, t)

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || isImeEnter(e)) return
      e.preventDefault()
      minimizeMeetingSheet()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  return (
    <div className="mtg-ended">
      <div className="vc-head mtg-head-center">
        <div className="vc-head-title">
          <span className="vc-bot-name" data-k="meeting-ended-title">{title}</span>
          <span className="mtg-head-sub">{botName}</span>
        </div>
      </div>

      <div className="mtg-ended-body">
        <div className={`mtg-reason-box${failed ? ' failed' : ''}`} role={failed ? 'alert' : 'status'}>
          {meetingReasonMessage(meeting, t)}
        </div>
        {hadJoined && (!failed || captionsCount > 0) ? (
          <p className="mtg-note" data-k="meeting-transcript-note">{t('對話紀錄在這個 Bot 的對話裡')}</p>
        ) : null}
      </div>

      <div className="vc-controls mtg-form-actions">
        {failed ? (
          <button
            type="button"
            className="btn primary vc-ended-btn"
            data-k="meeting-retry"
            onClick={() => openMeetingSetup(meeting.bot_id, botName)}
          >
            {t('再試一次')}
          </button>
        ) : null}
        <button type="button" className="btn vc-ended-btn" data-k="meeting-dismiss" onClick={minimizeMeetingSheet}>
          {t('關閉')}
        </button>
      </div>
    </div>
  )
}
