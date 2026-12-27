import { useEffect, useRef, useState } from 'react'
import { MOCK_MODE } from '../api'
import { useDialogFocus } from '../hooks/useDialogFocus'
import { useHoldToConfirm } from '../hooks/useHoldToConfirm'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { inVoiceCallBarSlot, useVoiceCallBarSlot } from '../store/voiceCallBarSlot'
import { formatCallClock } from '../components/voiceCallCopy'
import { formatAloneCountdown, meetingStateLabel } from './copy'
import { LEAVE_ICON, LISTEN_OFF_ICON, LISTEN_ON_ICON, SPEAK_CALLED_ICON, SPEAK_OFF_ICON, SPEAK_ON_ICON } from './icons'
import { MeetingActiveView } from './MeetingActiveView'
import { MeetingJoinSheet } from './MeetingJoinSheet'
import { MeetingWishesCard } from './MeetingWishesCard'
import { pushMockMeetingState, resetMockMeeting, setMockMeetingReconnecting } from './mock'
import {
  leaveMeetingAction,
  openMeetingSetup,
  openMeetingSheet,
  resetMeetingStoreForTest,
  toggleMeetingListen,
  toggleMeetingSpeakDefault,
  useMeetingStore,
} from './store'
import { isMeetingLive, meetingAssistantName, openWishesCount, type Meeting, type MeetingCaption } from './types'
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

  const barSlot = useVoiceCallBarSlot()
  const sheetRef = useRef<HTMLDivElement>(null)
  useDialogFocus(sheetOpen, sheetRef, {
    initialFocus: () => {
      const linkInput = sheetRef.current?.querySelector<HTMLInputElement>('input[name="meeting-link"]')
      const pwInput = sheetRef.current?.querySelector<HTMLInputElement>('input[name="meeting-password"]')
      if (linkInput && pwInput && linkInput.value.trim()) return pwInput
      return (
        sheetRef.current?.querySelector<HTMLElement>(
          '[data-k="meeting-minimize"], [data-k="meeting-later"], [data-k="meeting-close-done"], [data-k="meeting-dismiss"], input[name="meeting-link"]',
        ) ?? null
      )
    },
  })
  const [now, setNow] = useState(() => Date.now())

  const live = isMeetingLive(meeting?.state)
  const openWishes = openWishesCount(meeting)
  const leaveDisabled = busy || meeting?.state === 'leaving'
  const barLeaveHold = useHoldToConfirm(() => {
    if (!leaveDisabled) void leaveMeetingAction()
  })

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

  const targetBotId = meeting?.bot_id ?? setupBotId
  const resolvedBotName =
    bots.find((b) => b.id === targetBotId)?.name ?? setupBotName ?? targetBotId ?? ''

  const aloneClock = live && meeting ? formatAloneCountdown(meeting.alone_until, now) : null
  const alone = Boolean(aloneClock)
  const met = meeting?.met === true || hasMet
  const barGatesLocked = !meeting || meeting.state !== 'in_meeting' || alone || (meeting.participants !== null && meeting.participants !== 2)
  const joinedAtMs = live && meeting?.joined_at ? Date.parse(meeting.joined_at) : NaN
  const elapsed = !Number.isNaN(joinedAtMs) ? formatCallClock(Math.max(0, now - joinedAtMs)) : null
  const assistantName = meetingAssistantName(meeting)

  if (!live && openWishes === 0 && !sheetOpen) return null

  const renderSheetContent = () => {
    if (meeting && isMeetingLive(meeting.state)) {
      return <MeetingActiveView meeting={meeting} botName={resolvedBotName} />
    }
    if (inJoinForm && targetBotId) {
      return <MeetingJoinSheet botId={targetBotId} botName={resolvedBotName} />
    }
    if (meeting && (meeting.state === 'ended' || meeting.state === 'failed')) {
      return <MeetingWishesCard meeting={meeting} botName={resolvedBotName} />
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
          <button
            type="button"
            className={`mtg-bar-icon-btn leave${barLeaveHold.holding ? ' holding' : ''}`}
            data-k="meeting-bar-leave"
            aria-label={t('離開會議（按住 1 秒）')}
            title={t('離開會議（按住 1 秒）')}
            disabled={leaveDisabled}
            {...barLeaveHold.bind}
          >
            {barLeaveHold.holding ? (
              <svg className="vc-hold-ring" viewBox="0 0 44 44" aria-hidden="true">
                <circle cx="22" cy="22" r="19" fill="none" strokeWidth="3" transform="rotate(-90 22 22)" />
              </svg>
            ) : null}
            {LEAVE_ICON}
            {barLeaveHold.showHint ? <span className="vc-hold-bubble mtg-bar-hold-bubble">{t('按住才會離開')}</span> : null}
            <span className="vc-sr-only" aria-live="polite">{barLeaveHold.showHint ? t('按住才會離開') : ''}</span>
          </button>
          <button type="button" className="vc-bar-main" onClick={openMeetingSheet}>
            <span className="vc-bar-dot" aria-hidden="true">●</span>
            <span className="vc-bar-name">{resolvedBotName}</span>
            <span className="vc-bar-state" data-k="meeting-bar-state">
              {alone && aloneClock
                ? met
                  ? t('只剩 Claude · {clock}', { clock: aloneClock })
                  : t('等你加入 · {clock}', { clock: aloneClock })
                : meeting.state === 'in_meeting' && meeting.reconnecting === true
                  ? t('重新接上聲音…')
                  : meetingStateLabel(meeting.state, meeting.participants, t)}
            </span>
            {!alone && elapsed ? <span className="vc-bar-clock">{elapsed}</span> : null}
          </button>
          <div className="vc-bar-actions mtg-bar-icons">
            <button
              type="button"
              className={`mtg-bar-icon-btn gate${meeting.listen ? ' on' : ''}`}
              data-k="meeting-bar-listen"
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
              aria-pressed={meeting.speak !== 'off'}
              aria-label={
                meeting.speak === 'called'
                  ? t('發言：叫「{name}」才說', { name: assistantName })
                  : meeting.speak === 'free'
                    ? t('發言：自由發言')
                    : t('發言：不發言')
              }
              disabled={barGatesLocked || (pendingGate?.speak !== undefined && pendingGate.speak !== meeting.speak)}
              onClick={() => void toggleMeetingSpeakDefault()}
            >
              {meeting.speak === 'free' ? SPEAK_ON_ICON : meeting.speak === 'called' ? SPEAK_CALLED_ICON : SPEAK_OFF_ICON}
            </button>
          </div>
        </div>,
      ) : !live && openWishes > 0 ? inVoiceCallBarSlot(barSlot,
        <div className="vc-bar mtg-bar mtg-wishes-bar" role="status" aria-live="polite" data-k="meeting-wishes-bar">
          <button type="button" className="vc-bar-main mtg-wishes-bar-btn" onClick={openMeetingSheet}>
            <span className="vc-bar-dot" aria-hidden="true">●</span>
            <span className="vc-bar-name">{t('會後待辦 {n} 項', { n: openWishes })}</span>
            <span className="vc-bar-state">{resolvedBotName}</span>
          </button>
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
