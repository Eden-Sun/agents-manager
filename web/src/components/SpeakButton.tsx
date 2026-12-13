import { useEffect } from 'react'
import { useT } from '../lib/i18n'
import { useStore } from '../store/store'
import { loadVoiceOutput, speak, stopSpeaking, unlockSpeech, useSpeech, useVoiceOutput, voiceOutputOn } from './speechPlayer'
import { speechFailText } from './speechErrors'
import './voiceConversation.css'

export function SpeakButton({ messageId }: { messageId: string }) {
  const t = useT()
  const on = useVoiceOutput((s) => voiceOutputOn(s.settings))
  const loaded = useVoiceOutput((s) => s.loaded)
  const phase = useSpeech((s) => (s.messageId === messageId ? s.phase : 'idle'))
  useEffect(() => {
    if (!loaded) void loadVoiceOutput()
  }, [loaded])
  if (!on) return null
  const busy = phase !== 'idle'
  const label = phase === 'loading' ? t('正在產生語音…（按一下取消）') : phase === 'playing' ? t('停止朗讀') : t('朗讀這則回覆')
  return (
    <button
      type="button"
      className={`msg-translate msg-speak${busy ? ' active' : ''}`}
      data-k="speak"
      aria-label={label}
      title={label}
      aria-pressed={busy}
      onClick={() => {
        if (busy) {
          stopSpeaking()
          return
        }
        unlockSpeech()
        void speak(messageId).then((end) => {
          if (end !== 'failed') return
          useStore.getState().notify('error', speechFailText(t, useSpeech.getState().error))
        })
      }}
    >
      {busy ? STOP_GLYPH : SPEAKER_GLYPH}
    </button>
  )
}

const SPEAKER_GLYPH = (
  <svg viewBox="0 0 16 16" width="1em" height="1em" aria-hidden="true">
    <path d="M2.5 6h2.5l3.5-3v10l-3.5-3H2.5z" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinejoin="round" />
    <path d="M11 5.5a3.5 3.5 0 0 1 0 5M12.75 3.75a6 6 0 0 1 0 8.5" fill="none" stroke="currentColor" strokeWidth="1.4" strokeLinecap="round" />
  </svg>
)

const STOP_GLYPH = (
  <svg viewBox="0 0 16 16" width="1em" height="1em" aria-hidden="true">
    <rect x="4" y="4" width="8" height="8" rx="1.5" fill="currentColor" />
  </svg>
)
