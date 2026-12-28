import { useT } from '../lib/i18n'
import { phoneNotReadyCopy } from '../components/voiceCallCopy'
import { useStore } from '../store/store'
import { isVoiceCallLive, useVoiceCallStore } from '../store/voiceCall'
import { projectLead, useMeetingEntry } from './entry'
import { openMeetingSetup, openMeetingSheet, useMeetingStore } from './store'
import { isMeetingLive } from './types'
import './meeting.css'

export interface MeetingAction {
  mode: 'join' | 'return' | 'busy' | 'not-ready'
  label: string
  reason?: string
  run: () => void
}

const MEETING_ICON = (
  <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M15 10l4.553-2.276A1 1 0 0 1 21 8.618v6.764a1 1 0 0 1-1.447.894L15 14v-4z" />
    <rect x="3" y="6" width="12" height="12" rx="2" />
  </svg>
)

export function useMeetingAction(botId: string): MeetingAction | null {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const platform = useStore((s) => s.platform)
  const callPhase = useVoiceCallStore((s) => s.phase)
  const callBotId = useVoiceCallStore((s) => s.botId)
  const sameHostAsCall = useStore((s) => {
    if (!callBotId || !bot) return false
    const callBot = s.bots.find((b) => b.id === callBotId)
    if (!callBot) return false
    const hostOf = (pid: string | null) => s.projects.find((p) => p.id === pid)?.host || 'local'
    return hostOf(callBot.project_id) === hostOf(bot.project_id)
  })
  const meeting = useMeetingStore((s) => s.meeting)
  const chosen = useMeetingEntry((s) => s.project)
  const isEntry = useStore((s) => projectLead(s.projects.find((p) => p.id === chosen), s.bots)?.id === botId)
  if (!bot) return null

  const live = isMeetingLive(meeting?.state)
  const own = meeting?.bot_id === botId
  if (live && own) return { mode: 'return', label: t('回到會議'), run: openMeetingSheet }
  const call = bot.voiceCall
  if (!isEntry || !call) return null
  if (live) return { mode: 'busy', label: t('加入會議'), reason: t('已有進行中的會議'), run: () => {} }
  if (isVoiceCallLive(callPhase) && sameHostAsCall) {
    return { mode: 'busy', label: t('加入會議'), reason: t('這台主機已有進行中的通話'), run: () => {} }
  }
  if (!call.ready) {
    const info = phoneNotReadyCopy(call.reason, t, platform)
    return { mode: 'not-ready', label: t('加入會議'), reason: info.title, run: () => {} }
  }
  return { mode: 'join', label: t('加入會議'), run: () => openMeetingSetup(bot.id, bot.name) }
}

export function MeetingButton({ botId, phone = false }: { botId: string; phone?: boolean }) {
  const action = useMeetingAction(botId)
  const notify = useStore((s) => s.notify)
  if (!action) return null
  const cls = [
    phone ? 'icon-btn meeting-trigger' : 'icon-btn meeting-trigger icon-tip',
    action.mode === 'return' ? 'on-meeting' : '',
    action.mode === 'not-ready' ? 'not-ready' : '',
  ]
    .filter(Boolean)
    .join(' ')
  const tip = action.reason ? `${action.label}（${action.reason}）` : action.label
  const blocked = action.mode === 'busy' || action.mode === 'not-ready'
  return (
    <button
      type="button"
      className={cls}
      aria-label={tip}
      aria-pressed={action.mode === 'return'}
      data-tip={phone ? undefined : tip}
      data-k="meeting-join"
      disabled={blocked && !phone}
      aria-disabled={blocked && phone ? true : undefined}
      onClick={blocked && phone ? () => notify('info', tip) : action.run}
    >
      {MEETING_ICON}
    </button>
  )
}

export function MeetingManualJoin({ botId }: { botId: string }) {
  const t = useT()
  const action = useMeetingAction(botId)
  const notify = useStore((s) => s.notify)
  if (!action) return null
  const label = action.mode === 'return' ? action.label : t('手動加入')
  const tip = action.reason ? `${label}（${action.reason}）` : label
  const blocked = action.mode === 'busy' || action.mode === 'not-ready'
  return (
    <button
      type="button"
      className={`upcoming-manual-btn${action.mode === 'return' ? ' on-meeting' : ''}${action.mode === 'not-ready' ? ' not-ready' : ''}`}
      data-k="meeting-join"
      title={tip}
      aria-label={tip}
      aria-disabled={blocked ? true : undefined}
      onClick={blocked ? () => notify('info', tip) : action.run}
    >
      {label}
    </button>
  )
}

export function MeetingSwitcherItem({ botId, onDone }: { botId: string; onDone: () => void }) {
  const action = useMeetingAction(botId)
  if (!action) return null
  return (
    <div className="mtg-switcher-section">
      <button
        type="button"
        className="bot-switcher-item mtg-switcher-item"
        role="menuitem"
        tabIndex={-1}
        data-k="meeting-join-menu"
        disabled={action.mode === 'busy' || action.mode === 'not-ready'}
        onClick={() => {
          onDone()
          action.run()
        }}
      >
        {MEETING_ICON}
        <span className="mtg-switcher-copy">
          <span className="bot-switcher-name">{action.label}</span>
          {action.reason ? <span className="mtg-switcher-reason" data-k="meeting-menu-reason">{action.reason}</span> : null}
        </span>
      </button>
    </div>
  )
}
