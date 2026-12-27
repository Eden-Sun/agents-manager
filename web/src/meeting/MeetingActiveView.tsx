import { useEffect, useState } from 'react'
import { useT } from '../lib/i18n'
import { CallTalkLines } from '../components/CallTalkLines'
import type { CallTalkLine } from '../lib/callTalk'
import { formatRemainingTime, meetingStateLabel } from './copy'
import { LEAVE_ICON, LISTEN_OFF_ICON, LISTEN_ON_ICON, SPEAK_OFF_ICON, SPEAK_ON_ICON } from './icons'
import { leaveMeetingAction, minimizeMeetingSheet, toggleMeetingGate, updateMeetingLimit, useMeetingStore } from './store'
import type { Meeting, MeetingCaption } from './types'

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

      <p className="mtg-no-action-note" data-k="meeting-no-action-note">
        {t('會議中 Claude 不會動手做事；交代的事會列在會後清單')}
      </p>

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
