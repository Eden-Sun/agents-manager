import { useEffect, useState } from 'react'
import { useHoldToConfirm } from '../hooks/useHoldToConfirm'
import { useT } from '../lib/i18n'
import { isImeEnter } from '../lib/ime'
import { CallTalkLines } from '../components/CallTalkLines'
import { formatCallClock } from '../components/voiceCallCopy'
import type { CallTalkLine } from '../lib/callTalk'
import { formatAloneCountdown, meetingCodeMessage, meetingStateLabel } from './copy'
import {
  LEAVE_ICON,
  LISTEN_OFF_ICON,
  LISTEN_ON_ICON,
  MINIMIZE_ICON,
  SPEAK_CALLED_ICON,
  SPEAK_OFF_ICON,
  SPEAK_ON_ICON,
} from './icons'
import {
  leaveMeetingAction,
  minimizeMeetingSheet,
  setMeetingSpeakMode,
  toggleMeetingListen,
  useMeetingStore,
} from './store'
import { isMeetingPreparing, meetingAssistantName, type Meeting, type MeetingCaption, type MeetingSpeakMode } from './types'

function toTalkLines(captions: MeetingCaption[]): CallTalkLine[] {
  return captions.map((c) => ({
    id: `mc-${c.seq}`,
    who: c.who,
    text: c.text,
    at: c.at,
    ...(c.unheard ? { unheard: true } : {}),
  }))
}

function JoinProgress({ steps }: { steps: { key: string; label: string; done: boolean }[] }) {
  const t = useT()
  return (
    <ul className="mtg-progress">
      {steps.map((s) => (
        <li key={s.key} className={s.done ? 'done' : ''} data-k={`meeting-step-${s.key}`}>
          <span className="mtg-progress-mark" aria-hidden="true">{s.done ? '✓' : null}</span>
          <span>{s.label}</span>
          <span className="mtg-progress-state">{s.done ? t('完成') : t('進行中…')}</span>
        </li>
      ))}
    </ul>
  )
}

function SpeakGateButton({
  mode,
  assistantName,
  pending,
  disabled,
  pickerOpen,
  describedBy,
  onPress,
}: {
  mode: MeetingSpeakMode
  assistantName: string
  pending: boolean
  disabled: boolean
  pickerOpen: boolean
  describedBy?: string
  onPress: () => void
}) {
  const t = useT()
  const icon = mode === 'free' ? SPEAK_ON_ICON : mode === 'called' ? SPEAK_CALLED_ICON : SPEAK_OFF_ICON
  const stateText = pending
    ? t('切換中…')
    : mode === 'called'
      ? t('叫「{name}」才說', { name: assistantName })
      : mode === 'free'
        ? t('自由發言')
        : t('不發言')
  const ariaLabel =
    mode === 'called'
      ? t('發言：叫「{name}」才說', { name: assistantName })
      : mode === 'free'
        ? t('發言：自由發言')
        : t('發言：不發言')
  return (
    <button
      type="button"
      className={`vc-ctrl-btn mtg-gate-btn mtg-speak-btn mode-${mode}`}
      data-k="meeting-speak"
      aria-pressed={mode !== 'off'}
      aria-expanded={pickerOpen}
      aria-describedby={describedBy}
      aria-label={ariaLabel}
      disabled={disabled || pending}
      onClick={onPress}
    >
      {icon}
      <span className="mtg-gate-title">{t('發言')}</span>
      <span className="mtg-gate-state">{stateText}</span>
    </button>
  )
}

export function MeetingActiveView({ meeting, botName }: { meeting: Meeting; botName: string }) {
  const t = useT()
  const captions = useMeetingStore((s) => s.captions)
  const hasMet = useMeetingStore((s) => s.hasMet)
  const returnedNotice = useMeetingStore((s) => s.returnedNotice)
  const pendingGate = useMeetingStore((s) => s.pendingGate)
  const statusError = useMeetingStore((s) => s.statusError)
  const busy = useMeetingStore((s) => s.busy)
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 500)
    return () => clearInterval(id)
  }, [])

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || e.defaultPrevented || isImeEnter(e)) return
      e.preventDefault()
      minimizeMeetingSheet()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  const inMeeting = meeting.state === 'in_meeting'
  const preparing = isMeetingPreparing(meeting)
  const waitingForVoice = inMeeting && preparing
  const listenOn = meeting.listen === true
  const speakMode: MeetingSpeakMode = meeting.speak
  const assistantName = meetingAssistantName(meeting)
  const listenPending = pendingGate?.listen !== undefined && pendingGate.listen !== listenOn
  const speakPending = pendingGate?.speak !== undefined && pendingGate.speak !== speakMode
  const aloneClock = formatAloneCountdown(meeting.alone_until, now)
  const alone = Boolean(aloneClock)
  const reconnecting = inMeeting && meeting.reconnecting === true && !alone
  const met = meeting.met === true || hasMet
  const joinedAtMs = meeting.joined_at ? Date.parse(meeting.joined_at) : NaN
  const elapsed = !Number.isNaN(joinedAtMs) ? formatCallClock(Math.max(0, now - joinedAtMs)) : null
  const unexpectedPeople = inMeeting && !alone && meeting.participants !== null && meeting.participants !== 2
  const gatesLocked = !inMeeting || !meeting.ready || alone || unexpectedPeople
  const lines = toTalkLines(captions)
  const leaveDisabled = busy || meeting.state === 'leaving'
  const leaveHold = useHoldToConfirm(() => {
    if (!leaveDisabled) void leaveMeetingAction()
  })

  const showSpeakPicker = !gatesLocked && (speakMode !== 'off' || speakPending)
  const needListenHint = !gatesLocked && !listenOn && speakMode !== 'off'

  const onSpeakButtonPress = () => {
    if (speakMode === 'off') {
      void setMeetingSpeakMode('called')
    } else {
      void setMeetingSpeakMode('off')
    }
  }

  const chooseSpeakMode = (next: MeetingSpeakMode) => {
    if (next !== speakMode) {
      void setMeetingSpeakMode(next)
    }
  }

  return (
    <div className="mtg-active">
      <div className="vc-head mtg-head-center">
        <div className="vc-head-title">
          <span className="vc-bot-name">{botName}</span>
        </div>
      </div>

      <div className="mtg-captions-wrap">
        {lines.length > 0 ? (
          <CallTalkLines key={meeting.id} lines={lines} className="mtg-captions" speaker={assistantName} />
        ) : (
          <div className="mtg-captions-empty" role="status">
            {preparing ? (
              <JoinProgress
                steps={[
                  { key: 'page', label: t('進入會議'), done: inMeeting },
                  { key: 'voice', label: t('接通語音'), done: meeting.ready },
                ]}
              />
            ) : (
              <>
                <p>{inMeeting ? t('會議字幕會顯示在這裡') : meetingStateLabel(meeting.state, meeting.participants, t)}</p>
                <p className="mtg-captions-hint">{t('進入會議時聽取與發言預設關閉，需要時請點按下方按鈕開啟。')}</p>
              </>
            )}
          </div>
        )}
      </div>

      <p className="mtg-note" data-k="meeting-acts-note">
        {t('{name} 聽到的要求會真的去做', { name: assistantName })}
        {speakMode === 'called' ? ` · ${t('叫「{name}」它才會說話', { name: assistantName })}` : ''}
      </p>

      <div className="mtg-bottom">
        {unexpectedPeople ? (
          <div className="vc-banner attention" role="alert">
            <span>{t('偵測到會議人數不是 2 人，已立即關閉聽取與發言，即將自動離開。')}</span>
          </div>
        ) : null}

        {alone && aloneClock ? (
          <div className="vc-banner warn" role="status" data-k="meeting-alone-banner">
            <span>
              {met
                ? t('你已離開，{name} 會在 {clock} 後離開；你回來後要重新打開聽取與發言', { name: assistantName, clock: aloneClock })
                : t('會議裡還沒有人，{name} 會再等 {clock}；你進來後要打開聽取與發言', { name: assistantName, clock: aloneClock })}
            </span>
          </div>
        ) : null}

        {waitingForVoice ? (
          <div className="vc-banner warn" role="status" id="meeting-gates-reason" data-k="meeting-gates-reason">
            <span>{t('語音還沒接通，接通後才能打開聽取與發言')}</span>
          </div>
        ) : null}

        {returnedNotice && !waitingForVoice ? (
          <div className="vc-banner warn" role="status" data-k="meeting-returned-notice">
            <span>{t('你回來了，聽取與發言是關的')}</span>
          </div>
        ) : null}

        {needListenHint ? (
          <div className="vc-banner warn" role="status" data-k="meeting-listen-hint">
            <span>{t('先打開聽取，它才聽得到')}</span>
          </div>
        ) : null}

        {statusError ? (
          <p className="mtg-status-error" role="alert" data-k="meeting-status-error">
            {meetingCodeMessage(statusError.code, t, assistantName, true, statusError.message)}
          </p>
        ) : null}

        <div className="mtg-status-line" role="status" aria-live="polite" data-k="meeting-status-line">
          <div className="mtg-status-info">
            <span className={`mtg-status-dot${inMeeting ? ' live' : ''}`} aria-hidden="true">●</span>
            <span className="mtg-status-main">{waitingForVoice ? t('準備中') : reconnecting ? t('重新接上聲音…') : meetingStateLabel(meeting.state, meeting.participants, t)}</span>
          </div>
          {elapsed ? (
            <span className="mtg-status-time" data-k="meeting-elapsed">
              {elapsed}
            </span>
          ) : null}
        </div>

        {showSpeakPicker ? (
          <div className="mtg-speak-choices" role="group" aria-label={t('發言模式')} data-k="meeting-speak-choices">
            <button
              type="button"
              className={`btn mtg-speak-opt mode-off${speakMode === 'off' ? ' active' : ''}`}
              data-k="meeting-speak-opt-off"
              aria-pressed={speakMode === 'off'}
              disabled={speakPending}
              onClick={() => chooseSpeakMode('off')}
            >
              {t('不發言')}
            </button>
            <button
              type="button"
              className={`btn mtg-speak-opt mode-called${speakMode === 'called' ? ' active' : ''}`}
              data-k="meeting-speak-opt-called"
              aria-pressed={speakMode === 'called'}
              disabled={speakPending}
              onClick={() => chooseSpeakMode('called')}
            >
              {t('叫名字才說')}
            </button>
            <button
              type="button"
              className={`btn mtg-speak-opt mode-free${speakMode === 'free' ? ' active' : ''}`}
              data-k="meeting-speak-opt-free"
              aria-pressed={speakMode === 'free'}
              disabled={speakPending}
              onClick={() => chooseSpeakMode('free')}
            >
              {t('自由發言')}
            </button>
          </div>
        ) : null}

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
            aria-describedby={waitingForVoice ? 'meeting-gates-reason' : undefined}
            disabled={gatesLocked || listenPending}
            onClick={() => void toggleMeetingListen()}
          >
            {listenOn ? LISTEN_ON_ICON : LISTEN_OFF_ICON}
            <span className="mtg-gate-title">{t('聽取')}</span>
            <span className="mtg-gate-state">{listenPending ? t('切換中…') : listenOn ? t('已開啟') : t('已關閉')}</span>
          </button>

          <SpeakGateButton
            mode={speakMode}
            assistantName={assistantName}
            pending={speakPending}
            disabled={gatesLocked}
            pickerOpen={showSpeakPicker}
            describedBy={waitingForVoice ? 'meeting-gates-reason' : undefined}
            onPress={onSpeakButtonPress}
          />
        </div>
      </div>
    </div>
  )
}
