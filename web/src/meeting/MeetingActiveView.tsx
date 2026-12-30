import { useEffect, useRef, useState } from 'react'
import { SlideToEnd } from '../components/SlideToEnd'
import { useT } from '../lib/i18n'
import { isImeEnter } from '../lib/ime'
import { CallTalkLines } from '../components/CallTalkLines'
import { formatCallClock } from '../components/voiceCallCopy'
import { getMeetingApi } from './api'
import type { CallTalkLine } from '../lib/callTalk'
import { formatAloneCountdown, meetingCodeMessage, meetingStateLabel, meetingStateParts } from './copy'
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
  requestMeetingRepeat,
  setMeetingSpeakMode,
  setPresentation,
  toggleMeetingListen,
  useMeetingStore,
} from './store'
import { isMeetingPreparing, meetingAnswerSeconds, meetingAssistantName, type Meeting, type MeetingCaption, type MeetingSpeakMode } from './types'

function toTalkLines(captions: MeetingCaption[]): CallTalkLine[] {
  return captions.map((c) => ({
    id: `mc-${c.seq}`,
    who: c.who,
    text: c.text,
    at: c.at,
    ...(c.unheard ? { unheard: true } : {}),
    ...(c.speaker ? { speaker: c.speaker } : {}),
    ...(c.delivery ? { delivery: c.delivery } : {}),
    ...(c.delivery_reason ? { deliveryReason: c.delivery_reason } : {}),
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
      ? t('叫到「{name}」才發言', { name: assistantName })
      : mode === 'free'
        ? t('可主動發言')
        : t('不發言')
  const ariaLabel =
    mode === 'called'
      ? t('發言：叫到「{name}」才發言', { name: assistantName })
      : mode === 'free'
        ? t('發言：可主動發言')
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


function SlideTrialControls() {
  const t = useT()
  const [state, setState] = useState<{ sharing: boolean; slide: number } | null>(null)
  const [labels, setLabels] = useState<string[]>([])
  const [busy, setBusy] = useState(false)
  const [failed, setFailed] = useState<string | null>(null)

  const polling = useRef(false)
  const refreshState = async (quiet = false) => {
    if (polling.current) return
    polling.current = true
    try {
      const r = await getMeetingApi().slides('state')
      if (r && typeof r === 'object') {
        const m = r as { sharing?: unknown; slide?: unknown }
        setState({ sharing: m.sharing === true, slide: typeof m.slide === 'number' ? m.slide : 1 })
      }
    } catch {
      if (!quiet) setFailed('failed')
    } finally {
      polling.current = false
    }
  }

  const refreshLabels = async () => {
    try {
      const r = await getMeetingApi().slides('buttons')
      if (Array.isArray(r)) {
        setLabels(r.filter((x): x is string => typeof x === 'string'))
      }
    } catch {
      setFailed('failed')
    }
  }

  useEffect(() => {
    void refreshState()
    void refreshLabels()
  }, [])

  useEffect(() => {
    const tick = () => {
      if (document.hidden) return
      void refreshState(true)
    }
    const id = setInterval(tick, 2000)
    return () => clearInterval(id)
  }, [])

  const pressLabel = async (label: string) => {
    setBusy(true)
    setFailed(null)
    try {
      const r = await getMeetingApi().slides('share', label)
      const m = r && typeof r === 'object' ? (r as { ok?: unknown; reason?: unknown }) : null
      if (!m || m.ok !== true) {
        setFailed(typeof m?.reason === 'string' ? m.reason : 'failed')
      }
      await refreshLabels()
      await refreshState()
    } catch {
      setFailed('failed')
    } finally {
      setBusy(false)
    }
  }

  const run = async (cmd: string) => {
    setBusy(true)
    setFailed(null)
    try {
      await getMeetingApi().slides(cmd)
      await refreshState()
    } catch {
      setFailed('failed')
    } finally {
      setBusy(false)
    }
  }

  const sharing = state?.sharing === true
  const failText =
    failed === 'not_found'
      ? t('找不到分享按鈕')
      : failed === 'not_unique'
        ? t('分享按鈕不只一個')
        : failed === 'disabled'
          ? t('分享按鈕已停用')
          : t('投影片試驗操作失敗')
  return (
    <div className="mtg-speak-choices mtg-slide-trial" role="group" aria-label={t('投影片試驗')} data-k="meeting-slide-trial">
      <button type="button" className="btn mtg-speak-opt" data-k="meeting-slide-refresh" disabled={busy} onClick={() => void refreshLabels()}>
        {t('重新整理')}
      </button>
      {labels.map((label, i) => (
        <button
          key={i}
          type="button"
          className="btn mtg-speak-opt"
          data-k="meeting-slide-label"
          disabled={busy || sharing}
          onClick={() => void pressLabel(label)}
        >
          {label}
        </button>
      ))}
      <button type="button" className="btn mtg-speak-opt" data-k="meeting-slide-prev" disabled={busy || !sharing} onClick={() => void run('previous')}>
        {t('上一頁')}
      </button>
      <button type="button" className="btn mtg-speak-opt" data-k="meeting-slide-next" disabled={busy || !sharing} onClick={() => void run('next')}>
        {t('下一頁')}
      </button>
      <button type="button" className="btn mtg-speak-opt" data-k="meeting-slide-stop" disabled={busy || !sharing} onClick={() => void run('stop')}>
        {t('停止分享')}
      </button>
      <span className="mtg-slide-state" role="status" data-k="meeting-slide-state">
        {failed ? failText : sharing ? t('第 {n} 頁', { n: state?.slide ?? 1 }) : t('尚未分享')}
      </span>
    </div>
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
  const repeating = useMeetingStore((s) => s.repeating)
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
  const gatesLocked = !inMeeting || !meeting.ready
  const lines = toTalkLines(captions)
  const leaveDisabled = busy || meeting.state === 'leaving'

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

  const answerSeconds = inMeeting ? meetingAnswerSeconds(meeting, now) : 0
  const presenting = inMeeting && meeting.presentation === 'presenting'
  const canPresent = !gatesLocked && speakMode === 'called' && !meeting.presentation

  const latest = captions.findLast((c) => c.who === 'claude')
  const repeatable = !gatesLocked && latest && (latest.delivery === 'dropped' || latest.delivery === 'partly') ? latest : null
  const repeatWaiting = repeating || Boolean(meeting.repeat_seq)
  const repeatAction = (line: CallTalkLine) =>
    repeatable && line.id === `mc-${repeatable.seq}` ? (
      <button type="button" className="btn mtg-repeat" data-k="meeting-repeat" disabled={repeatWaiting} onClick={() => void requestMeetingRepeat(repeatable.seq)}>
        {repeatWaiting ? t('等它重說…') : t('請再說一次')}
      </button>
    ) : null

  const statusParts = !waitingForVoice && !reconnecting ? meetingStateParts(meeting.state, meeting.participants, t, meeting.title) : null

  return (
    <div className="mtg-active">
      <div className="vc-head mtg-head-center">
        <div className="vc-head-title">
          <span className="vc-bot-name">{botName}</span>
        </div>
      </div>

      <div className="mtg-captions-wrap">
        {lines.length > 0 ? (
          <CallTalkLines key={meeting.id} lines={lines} className="mtg-captions" speaker={assistantName} action={repeatAction} />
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
                <p>{inMeeting ? t('會議字幕會顯示在這裡') : meetingStateLabel(meeting.state, meeting.participants, t, meeting.title)}</p>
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
        {alone && aloneClock ? (
          <div className="vc-banner warn" role="status" data-k="meeting-alone-banner">
            <span>
              {met
                ? t('只剩 {name}，會在 {clock} 後離開', { name: assistantName, clock: aloneClock })
                : t('會議裡還沒有人，{name} 會再等 {clock}', { name: assistantName, clock: aloneClock })}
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
            <span>{t('有人加入，聽取與發言是關的')}</span>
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

        {answerSeconds > 0 ? (
          <div className="vc-banner warn mtg-talk-banner" role="status" data-k="meeting-qa-banner">
            <span>{t('問答中 · {n} 秒', { n: answerSeconds })}</span>
            <button type="button" className="btn mtg-talk-btn" data-k="meeting-qa-close" onClick={() => void setPresentation('end')}>
              {t('結束問答')}
            </button>
          </div>
        ) : null}

        {presenting ? (
          <div className="vc-banner warn mtg-talk-banner" role="status" data-k="meeting-presenting-banner">
            <span>{t('簡報模式中 · 可直接發言')}</span>
            <button type="button" className="btn mtg-talk-btn" data-k="meeting-presentation-qa" onClick={() => void setPresentation('qa')}>
              {t('進入問答（3 分鐘）')}
            </button>
            <button type="button" className="btn mtg-talk-btn" data-k="meeting-presentation-end" onClick={() => void setPresentation('end')}>
              {t('結束簡報')}
            </button>
          </div>
        ) : null}

        {canPresent ? (
          <button type="button" className="btn mtg-present-start" data-k="meeting-presentation-start" onClick={() => void setPresentation('start')}>
            {t('簡報模式')}
          </button>
        ) : null}

        <div className="mtg-status-line" role="status" aria-live="polite" data-k="meeting-status-line">
          <div className="mtg-status-info">
            <span className={`mtg-status-dot${inMeeting ? ' live' : ''}`} aria-hidden="true">●</span>
            <span className="mtg-status-main">
              {waitingForVoice
                ? t('準備中')
                : reconnecting
                  ? t('重新接上聲音…')
                  : statusParts?.title
                    ? (
                      <>
                        <span className="mtg-state-part">{statusParts.prefix}</span>
                        <span className="mtg-state-title">{statusParts.title}</span>
                        {statusParts.suffix ? <span className="mtg-state-part">{statusParts.suffix}</span> : null}
                      </>
                    )
                    : statusParts?.prefix ?? ''}
            </span>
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
              {t('叫名字才發言')}
            </button>
            <button
              type="button"
              className={`btn mtg-speak-opt mode-free${speakMode === 'free' ? ' active' : ''}`}
              data-k="meeting-speak-opt-free"
              aria-pressed={speakMode === 'free'}
              disabled={speakPending}
              onClick={() => chooseSpeakMode('free')}
            >
              {t('可主動發言')}
            </button>
          </div>
        ) : null}

        {meeting.slide_trial && meeting.state === 'in_meeting' && meeting.ready ? <SlideTrialControls /> : null}

        <div className="mtg-controls">
          <SlideToEnd className="vc-ctrl-btn hangup mtg-leave-btn" meeting data-k="meeting-leave" disabled={leaveDisabled} onConfirm={leaveMeetingAction} icon={LEAVE_ICON} />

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
