import { useT } from '../lib/i18n'
import { hangupVoiceCall, recheckVoiceCall, resumeHeldVoiceCall, restoreVoiceCallAudio, useVoiceCallStore } from '../store/voiceCall'
import './voiceCallHeld.css'

export function VoiceCallHeldPrompt() {
  const t = useT()
  const phase = useVoiceCallStore((s) => s.phase)
  const holdPrompt = useVoiceCallStore((s) => s.holdPrompt)
  const holdAway = useVoiceCallStore((s) => s.holdAway)
  const audioGesture = useVoiceCallStore((s) => s.audioGesture)
  const endingFailed = useVoiceCallStore((s) => s.endingFailed)
  const attachedElsewhere = useVoiceCallStore((s) => s.attachedElsewhere)
  const holdRetry = useVoiceCallStore((s) => s.holdRetry)

  if (phase === 'ending') {
    return (
      <div className="vc-held-box" role={endingFailed ? 'alert' : 'status'}>
        <strong>{endingFailed ? t('無法結束通話，請再試一次') : t('正在結束通話…')}</strong>
        <p className="vc-subtext">{t('在 Bot 端結束前，這通通話仍佔用這台電腦的麥克風。')}</p>
        {endingFailed ? (
          <div className="vc-held-actions">
            <button type="button" className="btn primary" onClick={() => hangupVoiceCall()}>
              {t('重試結束')}
            </button>
          </div>
        ) : null}
      </div>
    )
  }

  if (audioGesture) {
    return (
      <div className="vc-held-box" role="status">
        <button type="button" className="btn primary vc-held-btn" onClick={() => void restoreVoiceCallAudio()}>
          {t('點一下恢復通話')}
        </button>
      </div>
    )
  }
  if (phase === 'held' && attachedElsewhere) {
    return (
      <div className="vc-held-box" role="alert">
        <strong>{t('這通通話已在另一個分頁開啟')}</strong>
        <div className="vc-held-actions">
          <button type="button" className="btn primary" onClick={() => recheckVoiceCall()}>
            {t('再試一次')}
          </button>
          <button type="button" className="btn" onClick={() => hangupVoiceCall()}>
            {t('結束通話')}
          </button>
        </div>
      </div>
    )
  }
  if (phase === 'held' && holdRetry) {
    return (
      <div className="vc-held-box" role="alert">
        <strong>{holdRetry === 'mic' ? t('麥克風還沒開啟') : t('還沒接回保留中的通話')}</strong>
        <p className="vc-subtext">{holdRetry === 'mic' ? t('請允許麥克風權限，然後按重試。') : t('連線暫時接不上，按重試再接一次。')}</p>
        <div className="vc-held-actions">
          <button type="button" className="btn primary" onClick={() => recheckVoiceCall()}>
            {t('重試')}
          </button>
          <button type="button" className="btn" onClick={() => hangupVoiceCall()}>
            {t('結束通話')}
          </button>
        </div>
      </div>
    )
  }
  if (phase !== 'held' || !holdPrompt) return null
  return (
    <div className="vc-held-box" role="alert">
      <strong>{t('你有一通保留中的通話')}</strong>
      <p className="vc-subtext">{holdAway ? t('離開超過 1 分鐘了，要繼續這通通話嗎？') : t('要繼續這通通話嗎？')}</p>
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
