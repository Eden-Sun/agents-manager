import { useEffect, useRef, useState } from 'react'
import { MOCK_MODE } from '../api'
import { useDialogFocus } from '../hooks/useDialogFocus'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { inVoiceCallBarSlot, useVoiceCallBarSlot } from '../store/voiceCallBarSlot'
import { formatRemainingTime, meetingStateLabel } from './copy'
import { MeetingActiveView } from './MeetingActiveView'
import { MeetingJoinSheet } from './MeetingJoinSheet'
import { MeetingWishesCard } from './MeetingWishesCard'
import { pushMockMeetingState, resetMockMeeting } from './mock'
import {
  leaveMeetingAction,
  openMeetingSetup,
  openMeetingSheet,
  resetMeetingStoreForTest,
  useMeetingStore,
} from './store'
import { isMeetingLive, type Meeting, type MeetingCaption } from './types'
import './meeting.css'

declare global {
  interface Window {
    __meetingMock?: {
      openSetup: (botId: string, botName: string) => void
      setState: (meeting: Meeting | null, captions?: MeetingCaption[], opts?: { sheetOpen?: boolean }) => void
      reset: () => void
    }
  }
}

export function MeetingOverlay() {
  const t = useT()
  const meeting = useMeetingStore((s) => s.meeting)
  const sheetOpen = useMeetingStore((s) => s.sheetOpen)
  const setupBotId = useMeetingStore((s) => s.setupBotId)
  const setupBotName = useMeetingStore((s) => s.setupBotName)
  const busy = useMeetingStore((s) => s.busy)
  const bots = useStore((s) => s.bots)

  const barSlot = useVoiceCallBarSlot()
  const sheetRef = useRef<HTMLDivElement>(null)
  useDialogFocus(sheetOpen, sheetRef)
  const [now, setNow] = useState(() => Date.now())

  const live = isMeetingLive(meeting?.state)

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
        pushMockMeetingState(m, caps)
        if (opts?.sheetOpen !== undefined) {
          useMeetingStore.setState({ sheetOpen: opts.sheetOpen })
        }
      },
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

  const remaining = live && meeting ? formatRemainingTime(meeting.ends_at, now, t) : null

  if (!live && !sheetOpen) return null

  const renderSheetContent = () => {
    if (meeting && isMeetingLive(meeting.state)) {
      return <MeetingActiveView meeting={meeting} botName={resolvedBotName} />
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
          <button type="button" className="vc-bar-main" onClick={openMeetingSheet}>
            <span className="vc-bar-dot" aria-hidden="true">●</span>
            <span className="vc-bar-name">{resolvedBotName}</span>
            <span className="vc-bar-state">{meetingStateLabel(meeting.state, meeting.participants, t)}</span>
            <span className={`vc-pill mtg-pill${meeting.listen ? ' on' : ' muted'}`}>
              {meeting.listen ? t('聽取：開') : t('聽取：關')}
            </span>
            <span className={`vc-pill mtg-pill${meeting.speak ? ' on' : ' muted'}`}>
              {meeting.speak ? t('發言：開') : t('發言：關')}
            </span>
            {remaining ? <span className="vc-bar-clock">{remaining}</span> : null}
          </button>
          <div className="vc-bar-actions">
            <button
              type="button"
              className="mini-btn danger"
              aria-label={t('離開會議')}
              disabled={busy || meeting.state === 'leaving'}
              onClick={() => void leaveMeetingAction()}
            >
              {t('離開')}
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
