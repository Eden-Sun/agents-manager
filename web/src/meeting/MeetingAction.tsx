import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { isVoiceCallLive, useVoiceCallStore } from '../store/voiceCall'
import { HeadMoreMenu } from '../components/HeadMoreMenu'
import { openMeetingSetup, openMeetingSheet, useMeetingStore } from './store'
import { isMeetingLive } from './types'
import './meeting.css'

export interface MeetingAction {
  mode: 'join' | 'return' | 'busy' | 'not-ready'
  label: string
  run: () => void
}

const MEETING_ICON = (
  <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M15 10l4.553-2.276A1 1 0 0 1 21 8.618v6.764a1 1 0 0 1-1.447.894L15 14v-4z" />
    <rect x="3" y="6" width="12" height="12" rx="2" />
  </svg>
)

function useMeetingAction(botId: string): MeetingAction | null {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const callPhase = useVoiceCallStore((s) => s.phase)
  const meeting = useMeetingStore((s) => s.meeting)
  const call = bot?.voiceCall
  if (!bot || !call) return null

  const live = isMeetingLive(meeting?.state)
  if (live && meeting) {
    return meeting.bot_id === botId
      ? { mode: 'return', label: t('回到會議'), run: openMeetingSheet }
      : { mode: 'busy', label: t('已有進行中的會議'), run: () => {} }
  }
  if (isVoiceCallLive(callPhase)) {
    return { mode: 'busy', label: t('已有進行中的通話'), run: () => {} }
  }
  if (!call.ready) {
    return { mode: 'not-ready', label: t('加入會議（目前無法使用）'), run: () => {} }
  }
  return { mode: 'join', label: t('加入會議'), run: () => openMeetingSetup(bot.id, bot.name) }
}

export function MeetingButton({ botId }: { botId: string }) {
  const action = useMeetingAction(botId)
  if (!action) return null
  const cls = [
    'icon-btn meeting-trigger icon-tip',
    action.mode === 'return' ? 'on-meeting' : '',
    action.mode === 'not-ready' ? 'not-ready' : '',
  ]
    .filter(Boolean)
    .join(' ')
  return (
    <button
      type="button"
      className={cls}
      aria-label={action.label}
      aria-pressed={action.mode === 'return'}
      data-tip={action.label}
      data-k="meeting-join"
      disabled={action.mode === 'busy' || action.mode === 'not-ready'}
      onClick={action.run}
    >
      {MEETING_ICON}
    </button>
  )
}

export function MeetingHeaderMenu({ botId }: { botId: string }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const action = useMeetingAction(botId)
  if (!bot || !action) return null
  return (
    <HeadMoreMenu label={t('{name} 的會議操作', { name: bot.name })} triggerClassName="icon-btn head-menu-btn meeting-head-menu-btn">
      <button
        type="button"
        className="head-menu-item"
        role="menuitem"
        data-k="meeting-join-menu"
        disabled={action.mode === 'busy' || action.mode === 'not-ready'}
        onClick={action.run}
      >
        {action.label}
      </button>
    </HeadMoreMenu>
  )
}
