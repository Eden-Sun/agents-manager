import { PHONE_ICON, useVoiceCallAction } from './voiceCallAction'
import './voiceCall.css'

export function VoiceCallButton({ botId }: { botId: string }) {
  const call = useVoiceCallAction(botId)
  if (!call) return null
  const cls = ['icon-btn voice-call-trigger icon-tip', call.mode === 'return' ? 'on-call' : '', call.mode === 'not-ready' ? 'not-ready' : ''].filter(Boolean).join(' ')
  return (
    <button
      type="button"
      className={cls}
      aria-label={call.label}
      aria-pressed={call.mode === 'return'}
      data-tip={call.label}
      data-k="voice-call"
      disabled={call.mode === 'elsewhere'}
      onClick={call.run}
    >
      {PHONE_ICON}
    </button>
  )
}
