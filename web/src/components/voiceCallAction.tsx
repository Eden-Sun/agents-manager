import { useStore } from '../store/store'
import { isVoiceCallLive, openPhoneNotReady, openVoiceCallSheet, startVoiceCall, useVoiceCallStore } from '../store/voiceCall'
import { useT } from '../lib/i18n'
import { phoneNotReadyCopy } from './voiceCallCopy'

export interface VoiceCallAction {
  mode: 'start' | 'return' | 'elsewhere' | 'not-ready'
  label: string
  run: () => void
}

export function useVoiceCallAction(botId: string): VoiceCallAction | null {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const platform = useStore((s) => s.platform)
  const callBotId = useVoiceCallStore((s) => s.botId)
  const phase = useVoiceCallStore((s) => s.phase)
  const call = bot?.voiceCall
  if (!bot || !call) return null
  if (isVoiceCallLive(phase)) {
    return callBotId === botId
      ? { mode: 'return', label: t('回到語音通話畫面'), run: openVoiceCallSheet }
      : { mode: 'elsewhere', label: t('已有進行中的通話'), run: () => {} }
  }
  if (!call.ready) {
    return { mode: 'not-ready', label: t('語音通話（{reason}）', { reason: phoneNotReadyCopy(call.reason, t, platform).title }), run: () => openPhoneNotReady(bot.id) }
  }
  return { mode: 'start', label: t('語音通話'), run: () => void startVoiceCall(bot.id, bot.name) }
}

export const PHONE_ICON = (
  <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.5 19.5 0 0 1-6-6 19.79 19.79 0 0 1-3.07-8.67A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72 12.84 12.84 0 0 0 .7 2.81 2 2 0 0 1-.45 2.11L8.09 9.91a16 16 0 0 0 6 6l1.27-1.27a2 2 0 0 1 2.11-.45 12.84 12.84 0 0 0 2.81.7A2 2 0 0 1 22 16.92z" />
  </svg>
)
