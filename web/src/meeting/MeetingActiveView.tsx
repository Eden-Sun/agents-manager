import { useEffect, useState } from 'react'
import { useHoldToConfirm } from '../hooks/useHoldToConfirm'
import { useT } from '../lib/i18n'
import { CallTalkLines } from '../components/CallTalkLines'
import type { CallTalkLine } from '../lib/callTalk'
import { formatRemainingTime, meetingCodeMessage, meetingStateLabel } from './copy'
import { LEAVE_ICON, LISTEN_OFF_ICON, LISTEN_ON_ICON, MINIMIZE_ICON, SPEAK_OFF_ICON, SPEAK_ON_ICON } from './icons'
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

type SpeakGateMode = 'off' | 'on'

function SpeakGateButton({
  mode,
  pending,
  disabled,
  onToggle,
}: {
  mode: SpeakGateMode
  pending: boolean
  disabled: boolean
  onToggle: () => void
}) {
  const t = useT()
  const on = mode === 'on'
  return (
    <button
      type="button"
      className={`vc-ctrl-btn mtg-gate-btn${on ? ' on' : ''}`}
      data-k="meeting-speak"
      aria-pressed={on}
      disabled={disabled || pending}
      onClick={onToggle}
    >
      {on ? SPEAK_ON_ICON : SPEAK_OFF_ICON}
      <span className="mtg-gate-title">{t('發言')}</span>
      <span className="mtg-gate-state">{pending ? t('切換中…') : on ? t('已開啟') : t('已關閉')}</span>
    </button>
  )
}

export function MeetingActiveView({ meeting, botName }: { meeting: Meeting; botName: string }) {
  const t = useT()
  const captions = useMeetingStore((s) => s.captions)
  const pendingGate = useMeetingStore((s) => s.pendingGate)
  const limitMinutes = useMeetingStore((s) => s.limitMinutes)
  const statusErrorCode = useMeetingStore((s) => s.statusErrorCode)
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
  const leaveDisabled = busy || meeting.state === 'leaving'
  const leaveHold = useHoldToConfirm(() => {
    if (!leaveDisabled) void leaveMeetingAction()
  })

  const speakMode: SpeakGateMode = speakOn ? 'on' : 'off'
  const limitOptions: number[] =
    limitMinutes !== null && !LIMIT_OPTIONS.includes(limitMinutes as (typeof LIMIT_OPTIONS)[number])
      ? [...LIMIT_OPTIONS, limitMinutes].sort((a, b) => a - b)
      : [...LIMIT_OPTIONS]

  return (
    <div className="mtg-active">
      <div className="vc-head mtg-head-center">
        <div className="vc-head-title">
          <span className="vc-bot-name">{botName}</span>
        </div>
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

        {statusErrorCode ? (
          <p className="mtg-status-error" role="alert" data-k="meeting-status-error">
            {meetingCodeMessage(statusErrorCode, t, true)}
          </p>
        ) : null}

        <div className="mtg-status-line" role="status" aria-live="polite">
          <span className={`mtg-status-dot${inMeeting ? ' live' : ''}`} aria-hidden="true">●</span>
          <span className="mtg-status-main">{meetingStateLabel(meeting.state, meeting.participants, t)}</span>
          {remaining ? <span className="mtg-status-time">{remaining}</span> : null}
          {inMeeting ? (
            <label className="mtg-limit-ctl">
              <span className="sr-only">{t('調整時間上限')}</span>
              <select
                aria-label={t('調整時間上限')}
                data-k="meeting-limit-select"
                value={limitMinutes === null ? '' : String(limitMinutes)}
                onChange={(e) => {
                  const n = Number(e.target.value)
                  if (Number.isFinite(n) && n >= 5) void updateMeetingLimit(n)
                }}
              >
                {limitMinutes === null ? (
                  <option value="" disabled>
                    {t('調整')}
                  </option>
                ) : null}
                {limitOptions.map((m) => (
                  <option key={m} value={String(m)}>
                    {t('{n} 分', { n: m })}
                  </option>
                ))}
              </select>
            </label>
          ) : null}
        </div>

        <div className="mtg-controls">
          <button
            type="button"
            className={`vc-ctrl-btn hangup mtg-leave-btn${leaveHold.holding ? ' holding' : ''}`}
            data-k="meeting-leave"
            aria-label={t('離開會議（按住 1 秒）')}
            title={t('離開會議（按住 1 秒）')}
            disabled={leaveDisabled}
            {...leaveHold.bind}
          >
            <span className="vc-hold-icon-wrap">
              {leaveHold.holding ? (
                <svg className="vc-hold-ring" viewBox="0 0 44 44" aria-hidden="true">
                  <circle cx="22" cy="22" r="19" fill="none" strokeWidth="3" transform="rotate(-90 22 22)" />
                </svg>
              ) : null}
              {LEAVE_ICON}
            </span>
            <span className="mtg-ctrl-label">{leaveHold.showHint ? t('按住才會離開') : t('離開會議')}</span>
            <span className="vc-sr-only" aria-live="polite">{leaveHold.showHint ? t('按住才會離開') : ''}</span>
          </button>

          <button
            type="button"
            className="vc-ctrl-btn mtg-min-btn"
            data-k="meeting-minimize"
            onClick={minimizeMeetingSheet}
          >
            {MINIMIZE_ICON}
            <span className="mtg-ctrl-label">{t('縮小')}</span>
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
            <span className="mtg-gate-title">{t('聽取')}</span>
            <span className="mtg-gate-state">{listenPending ? t('切換中…') : listenOn ? t('已開啟') : t('已關閉')}</span>
          </button>

          <SpeakGateButton
            mode={speakMode}
            pending={speakPending}
            disabled={!inMeeting}
            onToggle={() => void toggleMeetingGate('speak')}
          />
        </div>
      </div>
    </div>
  )
}
