import { useT } from '../lib/i18n'
import { hangupVoiceCall, resumeHeldVoiceCall, restoreVoiceCallAudio, useVoiceCallStore } from '../store/voiceCall'
import './voiceCallHeld.css'

export function VoiceCallHeldPrompt() {
  const t = useT()
  const phase = useVoiceCallStore((s) => s.phase)
  const holdPrompt = useVoiceCallStore((s) => s.holdPrompt)
  const audioGesture = useVoiceCallStore((s) => s.audioGesture)

  if (audioGesture) {
    return (
      <div className="vc-held-box" role="status">
        <button type="button" className="btn primary vc-held-btn" onClick={() => void restoreVoiceCallAudio()}>
          {t('點一下恢復通話')}
        </button>
      </div>
    )
  }
  if (phase !== 'held' || !holdPrompt) return null
  return (
    <div className="vc-held-box" role="alert">
      <strong>{t('你有一通保留中的通話')}</strong>
      <p className="vc-subtext">{t('離開超過 1 分鐘了，要繼續這通通話嗎？')}</p>
      <div className="vc-held-actions">
        <button type="button" className="btn primary" onClick={() => void resumeHeldVoiceCall(true)}>
          {t('繼續通話')}
        </button>
        <button type="button" className="btn" onClick={() => hangupVoiceCall()}>
          {t('結束通話')}
        </button>
      </div>
    </div>
  )
}
