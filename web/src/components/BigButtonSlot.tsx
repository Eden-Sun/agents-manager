import { useEffect, useRef, useState } from 'react'
import { CALL_ARM_MS, useTapGuard } from '../hooks/usePhoneComposer'
import { phoneSendLabel, sendButtonLabel, sendButtonTitle, type ComposerLabelState } from '../lib/composerLabels'
import { useT } from '../lib/i18n'
import { PHONE_ICON, useVoiceCallAction, type VoiceCallAction } from './voiceCallAction'

export interface BigButtonSlotProps {
  botId: string
  dual: boolean
  state: ComposerLabelState
  text: string
  files: { ids: string[]; count: number; uploading: boolean; failed: boolean }
  sending: boolean
  retrying: boolean
  voiceBusy: boolean
  phoneBlocked: boolean
  note: 'sent' | 'queued' | null
  onSend: (ttl?: '5m' | '1h') => void
}

export function BigButtonSlot({ botId, dual, state, text, files, sending, retrying, voiceBusy, phoneBlocked, note, onSend }: BigButtonSlotProps) {
  const t = useT()
  const call = useVoiceCallAction(botId)
  const nothing = !text.trim() && files.ids.length === 0
  const busy = sending || files.uploading || files.failed
  const showCall = !dual && call !== null && text === '' && files.count === 0 && !busy && !voiceBusy && !phoneBlocked
  const flags = { sending, retrying, uploading: files.uploading, failed: files.failed }
  const label = phoneSendLabel(state, flags)
  const action = showCall ? `call:${call.mode}` : `send:${label.text}`
  const guard = useTapGuard(JSON.stringify([botId, action, text, files.ids]))
  const noteText = note === null || !nothing || busy || voiceBusy ? null : note === 'queued' ? t('✓ 已排隊') : t('✓ 已送出')
  const disabled = state.disabled || busy || voiceBusy || nothing
  const send = (ttl?: '5m' | '1h') => {
    if (guard.same()) onSend(ttl)
  }

  return (
    <div className={`big-slot${dual ? ' dual' : ''}`} onPointerDownCapture={guard.onDown} onKeyDownCapture={guard.onKey}>
      {showCall ? (
        <CallButton key={`${botId}:${call.mode}`} call={call} note={noteText} same={guard.same} />
      ) : dual ? (
        <div className="send-btns" role="group" aria-label={t('送出')}>
          {(['5m', '1h'] as const).map((ttl) => (
            <button
              key={ttl}
              type="button"
              className={`send-btn${ttl === '1h' ? ' long' : ''}${label.action ? '' : ' status'}`}
              data-ttl={ttl}
              disabled={disabled}
              aria-label={busy ? sendButtonLabel(state, { phone: false, ...flags }) : ttl === '5m' ? t('送出（快取 5 分）') : t('送出（快取 1 小時）')}
              title={ttl === '5m' ? t('快取保留 5 分鐘（Enter 也是這個）：寫入較便宜') : t('快取保留 1 小時：寫入貴 60%，適合下一次提問隔 5–60 分鐘；問完就走選 5 分鐘')}
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => send(ttl)}
            >
              {busy ? label.text : ttl}
            </button>
          ))}
        </div>
      ) : (
        <button
          key="send"
          type="button"
          className={`send-btn${noteText ? ' sent-note' : label.action ? '' : ' status'}`}
          disabled={disabled}
          aria-label={noteText ?? sendButtonLabel(state, { phone: false, ...flags })}
          title={sendButtonTitle(state, files.uploading, files.failed)}
          onMouseDown={(e) => e.preventDefault()}
          onClick={() => send()}
        >
          {noteText ?? label.text}
        </button>
      )}
    </div>
  )
}

function CallButton({ call, note, same }: { call: VoiceCallAction; note: string | null; same: () => boolean }) {
  const t = useT()
  const [armed, setArmed] = useState(false)
  const downArmed = useRef(true)
  useEffect(() => {
    const timer = setTimeout(() => setArmed(true), CALL_ARM_MS)
    return () => clearTimeout(timer)
  }, [])
  const waiting = !armed ? note : null
  return (
    <button
      type="button"
      className={`call-btn ${call.mode}${armed ? '' : ' waiting'}${waiting ? ' sent-note' : ''}`}
      data-k="voice-call"
      aria-label={waiting ?? call.label}
      aria-disabled={armed ? undefined : true}
      title={call.label}
      disabled={call.mode === 'elsewhere'}
      onPointerDown={() => {
        downArmed.current = armed
      }}
      onKeyDown={() => {
        downArmed.current = armed
      }}
      onClick={() => {
        const steady = same() && downArmed.current
        downArmed.current = true
        if (steady && armed) call.run()
      }}
    >
      {waiting ?? (call.mode === 'return' ? t('回通話') : PHONE_ICON)}
    </button>
  )
}
