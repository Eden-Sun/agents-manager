import { useEffect, useRef, useState } from 'react'
import { MOCK_MODE } from '../api'
import { useDialogFocus } from '../hooks/useDialogFocus'
import { MeetingLeaveButton } from './MeetingLeaveButton'
import { useT } from '../lib/i18n'
import { withProjectInitial } from '../lib/projectLabel'
import { useStore } from '../store/store'
import { inVoiceCallBarSlot, useVoiceCallBarSlot } from '../store/voiceCallBarSlot'
import { formatCallClock } from '../components/voiceCallCopy'
import { formatAloneCountdown, meetingStateParts } from './copy'
import { LEAVE_ICON, LISTEN_OFF_ICON, LISTEN_ON_ICON, SPEAK_CALLED_ICON, SPEAK_OFF_ICON, SPEAK_ON_ICON } from './icons'
import { MeetingActiveView } from './MeetingActiveView'
import { MeetingEndedCard } from './MeetingEndedCard'
import { MeetingJoinSheet } from './MeetingJoinSheet'
import { pushMockMeetingState, resetMockMeeting, setMockMeetingReconnecting } from './mock'
import {
  openMeetingSetup,
  openMeetingSheet,
  resetMeetingStoreForTest,
  toggleMeetingListen,
  toggleMeetingSpeakDefault,
  useMeetingStore,
} from './store'
import { isMeetingLive, isMeetingPreparing, meetingAnswerSeconds, meetingAssistantName, type Meeting, type MeetingCaption } from './types'
import './meeting.css'

declare global {
  interface Window {
    __meetingMock?: {
      openSetup: (botId: string, botName: string) => void
      setState: (meeting: Meeting | null, captions?: MeetingCaption[], opts?: { sheetOpen?: boolean; inJoinForm?: boolean }) => void
      setReconnecting: (on: boolean) => void
      reset: () => void
    }
  }
}

export function MeetingOverlay() {
  const t = useT()
  const meeting = useMeetingStore((s) => s.meeting)
  const sheetOpen = useMeetingStore((s) => s.sheetOpen)
  const inJoinForm = useMeetingStore((s) => s.inJoinForm)
  const setupBotId = useMeetingStore((s) => s.setupBotId)
  const setupBotName = useMeetingStore((s) => s.setupBotName)
  const hasMet = useMeetingStore((s) => s.hasMet)
  const pendingGate = useMeetingStore((s) => s.pendingGate)
  const busy = useMeetingStore((s) => s.busy)
  const bots = useStore((s) => s.bots)
  const projects = useStore((s) => s.projects)

  const barSlot = useVoiceCallBarSlot()
  const sheetRef = useRef<HTMLDivElement>(null)
  useDialogFocus(sheetOpen, sheetRef, {
    initialFocus: () =>
      sheetRef.current?.querySelector<HTMLElement>(
        '[data-k="meeting-minimize"], [data-k="meeting-dismiss"]',
      ) ?? null,
  })
  const [now, setNow] = useState(() => Date.now())

  const live = isMeetingLive(meeting?.state)
  const leaveDisabled = busy || meeting?.state === 'leaving'

  useEffect(() => {
    if (!live) return
    const id = setInterval(() => setNow(Date.now()), 1000)
    return () => clearInterval(id)
  }, [live])

  useEffect(() => {
    if (!MOCK_MODE) return
    window.__meetingMock = {
      openSetup: (botId, botName) => openMeetingSetup(botId, botName),
      setState: (m, caps, opts) => {
        if (opts?.inJoinForm !== undefined) {
          useMeetingStore.setState({
            inJoinForm: opts.inJoinForm,
            setupBotId: m?.bot_id ?? null,
            setupBotName: m?.bot_id ?? null,
          })
        }
        pushMockMeetingState(m, caps)
        if (opts?.sheetOpen !== undefined) {
          useMeetingStore.setState({ sheetOpen: opts.sheetOpen })
        }
      },
      setReconnecting: (on) => setMockMeetingReconnecting(on),
      reset: () => {
        resetMockMeeting()
        resetMeetingStoreForTest()
      },
    }
    return () => {
      delete window.__meetingMock
    }
  }, [])

  const targetBotId = (inJoinForm ? setupBotId : null) ?? meeting?.bot_id ?? setupBotId
  const targetBot = bots.find((b) => b.id === targetBotId)
  const targetProjectLabel = targetBot ? projects.find((p) => p.id === targetBot.project_id)?.label : undefined
  const resolvedBotName = withProjectInitial(targetBot?.name ?? setupBotName ?? targetBotId ?? '', targetProjectLabel)

  const aloneClock = live && meeting ? formatAloneCountdown(meeting.alone_until, now) : null
  const alone = Boolean(aloneClock)
  const waitingForVoice = meeting?.state === 'in_meeting' && isMeetingPreparing(meeting)
  const met = meeting?.met === true || hasMet
  const barGatesLocked = !meeting || meeting.state !== 'in_meeting' || !meeting.ready
  const joinedAtMs = live && meeting?.joined_at ? Date.parse(meeting.joined_at) : NaN
  const elapsed = !Number.isNaN(joinedAtMs) ? formatCallClock(Math.max(0, now - joinedAtMs)) : null
  const assistantName = meetingAssistantName(meeting)
  const answerSeconds = meeting?.state === 'in_meeting' ? meetingAnswerSeconds(meeting, now) : 0
  const barStateParts =
    !waitingForVoice && !(alone && aloneClock) && !(meeting?.state === 'in_meeting' && meeting.reconnecting === true) && meeting
      ? meetingStateParts(meeting.state, meeting.participants, t, meeting.title)
      : null

  if (!live && !sheetOpen) return null

  const renderSheetContent = () => {
    if (meeting && isMeetingLive(meeting.state)) {
      return <MeetingActiveView meeting={meeting} botName={resolvedBotName} />
    }
    if (inJoinForm && targetBotId) {
      return <MeetingJoinSheet botId={targetBotId} botName={resolvedBotName} />
    }
    if (meeting && (meeting.state === 'ended' || meeting.state === 'failed')) {
      return <MeetingEndedCard meeting={meeting} botName={resolvedBotName} />
    }
    if (targetBotId) {
      return <MeetingJoinSheet botId={targetBotId} botName={resolvedBotName} />
    }
    return null
  }

  return (
    <>
      {live && meeting ? inVoiceCallBarSlot(barSlot,
        <div className="vc-bar mtg-bar" role="status" aria-live="polite" data-k="meeting-bar">
          <MeetingLeaveButton name={assistantName} dataK="meeting-bar-leave" className="mtg-bar-icon-btn leave mtg-bar-leave-btn" icon={LEAVE_ICON} label={t('離開')} labelClass="mtg-bar-leave-label" disabled={leaveDisabled} />
          <button type="button" className="vc-bar-main" onClick={openMeetingSheet}>
            <span className="vc-bar-dot" aria-hidden="true">●</span>
            <span className="vc-bar-name">{resolvedBotName}</span>
            <span className="vc-bar-state" data-k="meeting-bar-state">
              {answerSeconds > 0
                ? <span data-k="meeting-bar-qa">{t('問答中 · {n} 秒', { n: answerSeconds })}</span>
                : waitingForVoice
                ? t('準備中')
                : alone && aloneClock
                  ? met
                    ? t('只剩 {name} · {clock}', { name: assistantName, clock: aloneClock })
                    : t('等你加入 · {clock}', { clock: aloneClock })
                  : meeting.state === 'in_meeting' && meeting.reconnecting === true
                    ? t('重新接上聲音…')
                    : barStateParts?.title
                      ? (
                        <>
                          <span className="mtg-state-part">{barStateParts.prefix}</span>
                          <span className="mtg-state-title">{barStateParts.title}</span>
                          {barStateParts.suffix ? <span className="mtg-state-part">{barStateParts.suffix}</span> : null}
                        </>
                      )
                      : barStateParts?.prefix ?? ''}
            </span>
            {!alone && elapsed ? <span className="vc-bar-clock">{elapsed}</span> : null}
          </button>
          <div className="vc-bar-actions mtg-bar-icons">
            <button
              type="button"
              className={`mtg-bar-icon-btn gate${meeting.listen ? ' on' : ''}`}
              data-k="meeting-bar-listen"
              title={waitingForVoice ? t('語音還沒接通，接通後才能打開聽取與發言') : undefined}
              aria-pressed={meeting.listen}
              aria-label={meeting.listen ? t('聽取會議：已開啟') : t('聽取會議：已關閉')}
              disabled={barGatesLocked || (pendingGate?.listen !== undefined && pendingGate.listen !== meeting.listen)}
              onClick={() => void toggleMeetingListen()}
            >
              {meeting.listen ? LISTEN_ON_ICON : LISTEN_OFF_ICON}
            </button>
            <button
              type="button"
              className={`mtg-bar-icon-btn gate mtg-bar-speak mode-${meeting.speak}`}
              data-k="meeting-bar-speak"
              title={waitingForVoice ? t('語音還沒接通，接通後才能打開聽取與發言') : undefined}
              aria-pressed={meeting.speak !== 'off'}
              aria-label={
                meeting.speak === 'called'
                  ? t('發言：叫到「{name}」才發言', { name: assistantName })
                  : meeting.speak === 'free'
                    ? t('發言：可主動發言')
                    : t('發言：不發言')
              }
              disabled={barGatesLocked || (pendingGate?.speak !== undefined && pendingGate.speak !== meeting.speak)}
              onClick={() => void toggleMeetingSpeakDefault()}
            >
              {meeting.speak === 'free' ? SPEAK_ON_ICON : meeting.speak === 'called' ? SPEAK_CALLED_ICON : SPEAK_OFF_ICON}
            </button>
          </div>
        </div>,
      ) : null}

      {sheetOpen ? (
        <div className="vc-backdrop" role="dialog" aria-modal="true" aria-label={t('{name} 會議', { name: resolvedBotName })}>
          <div ref={sheetRef} className="vc-sheet mtg-sheet" data-k="meeting-sheet">
            {renderSheetContent()}
          </div>
        </div>
      ) : null}
    </>
  )
}
