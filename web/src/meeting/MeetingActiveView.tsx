import { useEffect, useState } from 'react'
import { useT } from '../lib/i18n'
import { CallTalkLines } from '../components/CallTalkLines'
import type { CallTalkLine } from '../lib/callTalk'
import { formatRemainingTime, meetingStateLabel } from './copy'
import { leaveMeetingAction, minimizeMeetingSheet, toggleMeetingGate, updateMeetingLimit, useMeetingStore } from './store'
import type { Meeting, MeetingCaption } from './types'

const LISTEN_ON_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M3 18v-6a9 9 0 0 1 18 0v6" />
    <path d="M21 19a2 2 0 0 1-2 2h-1a2 2 0 0 1-2-2v-3a2 2 0 0 1 2-2h3z" />
    <path d="M3 19a2 2 0 0 0 2 2h1a2 2 0 0 0 2-2v-3a2 2 0 0 0-2-2H3z" />
  </svg>
)

const LISTEN_OFF_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <line x1="2" y1="2" x2="22" y2="22" />
    <path d="M3 18v-6a9 9 0 0 1 14.12-7.42" />
    <path d="M21 12v6" />
    <path d="M3 19a2 2 0 0 0 2 2h1a2 2 0 0 0 2-2v-3a2 2 0 0 0-2-2H3z" />
  </svg>
)

const SPEAK_ON_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M12 2a3 3 0 0 0-3 3v7a3 3 0 0 0 6 0V5a3 3 0 0 0-3-3z" />
    <path d="M19 10v2a7 7 0 0 1-14 0v-2" />
    <line x1="12" y1="19" x2="12" y2="22" />
  </svg>
)

const SPEAK_OFF_ICON = (
  <svg width="20" height="20" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <line x1="2" y1="2" x2="22" y2="22" />
    <path d="M18.89 13.23A7.12 7.12 0 0 0 19 12v-2" />
    <path d="M5 10v2a7 7 0 0 0 12 5" />
    <path d="M15 9.34V5a3 3 0 0 0-5.68-1.33" />
    <path d="M9 9v3a3 3 0 0 0 5.12 2.12" />
    <line x1="12" y1="19" x2="12" y2="22" />
  </svg>
)

const LEAVE_ICON = (
  <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4" />
    <polyline points="16 17 21 12 16 7" />
    <line x1="21" y1="12" x2="9" y2="12" />
  </svg>
)

const LIMIT_OPTIONS = [15, 30, 45, 60, 90, 120] as const

function toTalkLines(captions: MeetingCaption[]): CallTalkLine[] {
  return captions.map((c) => ({
    id: `mc-${c.seq}`,
    who: c.who,
    text: c.text,
    at: c.at,
  }))
}

export function MeetingActiveView({ meeting, botName }: { meeting: Meeting; botName: string }) {
  const t = useT()
  const captions = useMeetingStore((s) => s.captions)
  const pendingGate = useMeetingStore((s) => s.pendingGate)
  const busy = useMeetingStore((s) => s.busy)
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 500)
    return () => clearInterval(id)
  }, [])

  const inMeeting = meeting.state === 'in_meeting'
  const listenOn = meeting.listen === true
  const speakOn = meeting.speak === true
  const listenPending = pendingGate?.listen !== undefined && pendingGate.listen !== listenOn
  const speakPending = pendingGate?.speak !== undefined && pendingGate.speak !== speakOn
  const remaining = formatRemainingTime(meeting.ends_at, now, t)
  const remainingMs = meeting.ends_at ? Date.parse(meeting.ends_at) - now : null
  const endingSoon = remainingMs !== null && !Number.isNaN(remainingMs) && remainingMs > 0 && remainingMs <= 120_000
  const unexpectedPeople = inMeeting && meeting.participants !== null && meeting.participants !== 2
  const lines = toTalkLines(captions)

  return (
    <div className="mtg-active">
      <div className="vc-head">
        <button type="button" className="mini-btn" onClick={minimizeMeetingSheet}>
          {t('縮小')}
        </button>
        <div className="vc-head-title">
          <span className="vc-bot-name">{botName}</span>
        </div>
        <button type="button" className="mini-btn" aria-label={t('縮小')} onClick={minimizeMeetingSheet}>
          ✕
        </button>
      </div>

      <div className="mtg-captions-wrap">
        {lines.length > 0 ? (
          <CallTalkLines key={meeting.id} lines={lines} className="mtg-captions" />
        ) : (
          <div className="mtg-captions-empty" role="status">
            <p>{inMeeting ? t('會議字幕會顯示在這裡') : meetingStateLabel(meeting.state, meeting.participants, t)}</p>
            <p className="mtg-captions-hint">{t('進入會議時聽取與發言預設關閉，需要時請點按下方按鈕開啟。')}</p>
          </div>
        )}
      </div>

      <div className="mtg-bottom">
        {unexpectedPeople ? (
          <div className="vc-banner attention" role="alert">
            <span>{t('偵測到會議人數不是 2 人，已立即關閉聽取與發言，即將自動離開。')}</span>
          </div>
        ) : null}

        {endingSoon && inMeeting ? (
          <div className="vc-banner warn" role="status">
            <span>{t('會議即將到達時間上限，可在下方延長時間或先離開。')}</span>
          </div>
        ) : null}

        <div className="mtg-status-line" role="status" aria-live="polite">
          <span className="mtg-status-main">{meetingStateLabel(meeting.state, meeting.participants, t)}</span>
          {remaining ? <span className="mtg-status-time">{remaining}</span> : null}
          {inMeeting ? (
            <label className="mtg-limit-ctl">
              <span className="sr-only">{t('調整時間上限')}</span>
              <select
                aria-label={t('調整時間上限')}
                defaultValue="30"
                onChange={(e) => void updateMeetingLimit(Number(e.target.value))}
              >
                {LIMIT_OPTIONS.map((m) => (
                  <option key={m} value={m}>
                    {t('上限 {n} 分', { n: m })}
                  </option>
                ))}
              </select>
            </label>
          ) : null}
        </div>

        <div className="mtg-controls">
          <button
            type="button"
            className="vc-ctrl-btn hangup mtg-leave-btn"
            data-k="meeting-leave"
            disabled={busy || meeting.state === 'leaving'}
            onClick={() => void leaveMeetingAction()}
          >
            {LEAVE_ICON}
            <span>{t('離開會議')}</span>
          </button>

          <button
            type="button"
            className={`vc-ctrl-btn mtg-gate-btn${listenOn ? ' on' : ''}`}
            data-k="meeting-listen"
            aria-pressed={listenOn}
            disabled={!inMeeting || listenPending}
            onClick={() => void toggleMeetingGate('listen')}
          >
            {listenOn ? LISTEN_ON_ICON : LISTEN_OFF_ICON}
            <span className="mtg-gate-title">{t('聽取會議')}</span>
            <span className="mtg-gate-state">{listenPending ? t('切換中…') : listenOn ? t('已開啟') : t('已關閉')}</span>
          </button>

          <button
            type="button"
            className={`vc-ctrl-btn mtg-gate-btn${speakOn ? ' on' : ''}`}
            data-k="meeting-speak"
            aria-pressed={speakOn}
            disabled={!inMeeting || speakPending}
            onClick={() => void toggleMeetingGate('speak')}
          >
            {speakOn ? SPEAK_ON_ICON : SPEAK_OFF_ICON}
            <span className="mtg-gate-title">{t('允許發言')}</span>
            <span className="mtg-gate-state">{speakPending ? t('切換中…') : speakOn ? t('已開啟') : t('已關閉')}</span>
          </button>
        </div>
      </div>
    </div>
  )
}
