import { useStore } from '../store/store'
import {
  isVoiceCallLive,
  leaveBotPhoneMode,
  openPhoneNotReady,
  openVoiceCallSheet,
  startVoiceCall,
  useVoiceCallStore,
} from '../store/voiceCall'
import { useT } from '../lib/i18n'
import { phoneNotReadyCopy } from './voiceCallCopy'
import './voiceCall.css'

const PHONE_ICON = (
  <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M22 16.92v3a2 2 0 0 1-2.18 2 19.79 19.79 0 0 1-8.63-3.07 19.5 19.5 0 0 1-6-6 19.79 19.79 0 0 1-3.07-8.67A2 2 0 0 1 4.11 2h3a2 2 0 0 1 2 1.72 12.84 12.84 0 0 0 .7 2.81 2 2 0 0 1-.45 2.11L8.09 9.91a16 16 0 0 0 6 6l1.27-1.27a2 2 0 0 1 2.11-.45 12.84 12.84 0 0 0 2.81.7A2 2 0 0 1 22 16.92z" />
  </svg>
)

export function VoiceCallButton({ botId }: { botId: string }) {
  const t = useT()
  const bot = useStore((s) => s.bots.find((b) => b.id === botId) ?? null)
  const callBotId = useVoiceCallStore((s) => s.botId)
  const phase = useVoiceCallStore((s) => s.phase)
  const leaving = useVoiceCallStore((s) => s.leavingBotId === botId)

  const phone = bot?.phone
  if (!bot || !phone) return null

  const live = isVoiceCallLive(phase)
  const onThisBot = live && callBotId === botId
  const onOtherBot = live && callBotId !== botId
  const notReady = !phone.ready && phone.mode === 'off'
  const returning = phone.mode === 'returning'
  const stuck = phone.mode === 'stuck'
  const switching = phone.mode === 'switching'
  const modeOn = phone.mode === 'on'
  const redialBlocked = modeOn && !onThisBot && (phone.waiting === 'permission' || phone.waiting === 'draft')

  const label = onThisBot
    ? t('回到語音通話畫面')
    : onOtherBot
      ? t('已有進行中的通話')
      : notReady
        ? t('語音通話（{reason}）', { reason: phoneNotReadyCopy(phone.reason, t).title })
        : returning
          ? t('正在切回一般模式…')
          : stuck
            ? t('切回一般模式失敗，按一下重試')
            : switching
              ? t('切換語音模式中…')
              : redialBlocked
                ? t('需先到終端處理後才能再撥')
                : modeOn
                  ? t('語音模式待命中，再撥一通')
                  : t('語音通話')

  const disabled = onOtherBot || returning || leaving || (switching && !onThisBot) || redialBlocked
  const cls = [
    'icon-btn voice-call-trigger icon-tip',
    onThisBot || switching || modeOn ? 'on-call' : '',
    notReady ? 'not-ready' : '',
    stuck ? 'is-stuck' : '',
  ]
    .filter(Boolean)
    .join(' ')

  return (
    <button
      type="button"
      className={cls}
      aria-label={label}
      aria-pressed={onThisBot || modeOn || switching}
      data-tip={label}
      data-k="voice-call"
      disabled={disabled}
      onClick={() => {
        if (onThisBot) openVoiceCallSheet()
        else if (notReady) openPhoneNotReady(bot.id)
        else if (stuck) void leaveBotPhoneMode(bot.id)
        else void startVoiceCall(bot.id, bot.name)
      }}
    >
      {PHONE_ICON}
    </button>
  )
}
