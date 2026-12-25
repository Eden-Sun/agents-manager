import { useCallback, useEffect, useRef, useState, type ReactNode } from 'react'
import { useT } from '../lib/i18n'
import { transcribeVoice, type Transcribe } from '../api/voice'
import { composerState, useStore, type StoreState } from '../store/store'
import { micFailure, newVoiceRequestId, type VoiceSupport } from '../lib/voiceInput'
import { currentVoiceSupport } from '../lib/voiceRecorder'
import { acquireMic, releaseMic, useMicLock } from '../lib/micLock'
import { startVadRecorder, type StartVadRecorder, type VadRecorder } from '../lib/vadRecorder'
import { loadVoiceOutput, speak, stopSpeaking, unlockSpeech, useVoiceOutput, voiceOutputOn, type SpeechEnd } from './speechPlayer'
import { speechFailText } from './speechErrors'
import './voiceConversation.css'

export type ConversationPhase = 'off' | 'listening' | 'transcribing' | 'waiting' | 'speaking' | 'paused'

export interface ConversationDeps {
  support: () => VoiceSupport
  startRecorder: StartVadRecorder
  transcribe: Transcribe
  speak: (messageId: string) => Promise<SpeechEnd>
  stopSpeaking: () => void
  waitMs: number
}

const DEFAULT_DEPS: ConversationDeps = { support: currentVoiceSupport, startRecorder: startVadRecorder, transcribe: transcribeVoice, speak, stopSpeaking, waitMs: 15 * 60_000 }

export function assistantIds(s: StoreState, botId: string): Set<string> {
  return new Set((s.messages[botId] ?? []).filter((m) => m.role === 'assistant').map((m) => m.id))
}

export function finishedReply(s: StoreState, botId: string, before: Set<string>): string | null {
  if (s.runs[botId]?.agent_status === 'working' || composerState(s, botId).inFlightTurnId !== null) return null
  const fresh = (s.messages[botId] ?? []).filter((m) => m.role === 'assistant' && !before.has(m.id) && m.content.trim() !== '')
  return fresh.at(-1)?.id ?? null
}

type Note = { tone: 'info' | 'error'; text: string } | null

export function useVoiceConversation({ botId, disabled, deps = DEFAULT_DEPS }: { botId: string; disabled?: boolean; deps?: ConversationDeps }): {
  button: ReactNode
  bar: ReactNode
  active: boolean
} {
  const t = useT()
  const on = useVoiceOutput((s) => voiceOutputOn(s.settings))
  const loaded = useVoiceOutput((s) => s.loaded)
  const [support] = useState(deps.support)
  const callActive = useMicLock((s) => s.owner === 'call')
  const [phase, setPhase] = useState<ConversationPhase>('off')
  const [note, setNote] = useState<Note>(null)
  const [heard, setHeard] = useState('')
  const session = useRef(0)
  const rec = useRef<VadRecorder | null>(null)
  const abort = useRef<AbortController | null>(null)
  const unsub = useRef<(() => void) | null>(null)
  const wake = useRef<{ release: () => Promise<void> } | null>(null)
  const finishRef = useRef<(sess: number) => Promise<void>>(async () => undefined)

  useEffect(() => {
    if (!loaded) void loadVoiceOutput()
  }, [loaded])

  const teardown = useCallback(() => {
    rec.current?.cancel()
    rec.current = null
    abort.current?.abort()
    abort.current = null
    unsub.current?.()
    unsub.current = null
    deps.stopSpeaking()
    releaseMic('conversation')
  }, [deps])

  const end = useCallback(
    (next: 'off' | 'paused', why: Note = null) => {
      session.current++
      teardown()
      void wake.current?.release().catch(() => undefined)
      wake.current = null
      setPhase(next)
      setNote(why)
    },
    [teardown],
  )

  useEffect(() => () => end('off'), [end, botId])

  const listen = useCallback(
    async (sess: number) => {
      if (session.current !== sess) return
      if (!acquireMic('conversation', () => end('paused', { tone: 'info', text: t('已切換至語音通話，語音對話已暫停') }))) {
        end('paused', { tone: 'info', text: t('語音通話進行中，無法同時使用語音對話') })
        return
      }
      setPhase('listening')
      try {
        const r = await deps.startRecorder({
          onVerdict: (verdict) => {
            if (session.current !== sess) return
            if (verdict === 'no-speech') {
              end('paused', { tone: 'info', text: t('一段時間沒聽到聲音，語音對話已暫停') })
              return
            }
            void finishRef.current(sess)
          },
          onInterrupt: () => {
            if (session.current === sess) end('paused', { tone: 'error', text: t('錄音被中斷（來電、鎖屏或麥克風拔除），語音對話已暫停') })
          },
        })
        if (session.current !== sess) {
          r.cancel()
          return
        }
        rec.current = r
      } catch (e) {
        if (session.current !== sess) return
        const f = micFailure(e)
        end('paused', {
          tone: 'error',
          text: f === 'denied' ? t('麥克風權限被拒絕：到瀏覽器網址列左側的網站設定，把麥克風改成允許後再試') : t('麥克風沒有啟動，請再試一次'),
        })
      }
    },
    [deps, end, t],
  )

  const reply = useCallback(
    async (sess: number, messageId: string) => {
      if (session.current !== sess) return
      setPhase('speaking')
      const out = await deps.speak(messageId)
      if (session.current !== sess) return
      if (out === 'failed') setNote({ tone: 'error', text: speechFailText(t, null) })
      void listen(sess)
    },
    [deps, listen, t],
  )

  const send = useCallback(
    async (sess: number, text: string) => {
      const state = useStore.getState()
      const cs = composerState(state, botId)
      if (cs.disabled) {
        end('paused', { tone: 'error', text: cs.reason || t('目前無法送出訊息') })
        return
      }
      const before = assistantIds(state, botId)
      setHeard(text)
      setPhase('waiting')
      const ok = await state.sendPrompt(botId, text, [], false, Boolean(cs.autoStart), undefined, true)
      if (session.current !== sess) return
      if (!ok) {
        end('paused', { tone: 'error', text: t('送出失敗，語音對話已暫停') })
        return
      }
      const timer = setTimeout(() => {
        if (session.current === sess) end('paused', { tone: 'info', text: t('等回覆太久，語音對話已暫停') })
      }, deps.waitMs)
      const check = (s: StoreState) => {
        const id = finishedReply(s, botId, before)
        if (!id || session.current !== sess) return
        clearTimeout(timer)
        unsub.current?.()
        unsub.current = null
        void reply(sess, id)
      }
      const stop = useStore.subscribe(check)
      unsub.current = () => {
        clearTimeout(timer)
        stop()
      }
      check(useStore.getState())
    },
    [botId, deps.waitMs, end, reply, t],
  )

  const finishTurn = useCallback(
    async (sess: number) => {
      const r = rec.current
      rec.current = null
      if (!r || session.current !== sess) return
      const blob = await r.stop()
      if (session.current !== sess) return
      if (blob.size === 0) {
        void listen(sess)
        return
      }
      setPhase('transcribing')
      const ctl = new AbortController()
      abort.current = ctl
      try {
        const res = await deps.transcribe(botId, blob, newVoiceRequestId(), ctl.signal)
        if (session.current !== sess) return
        abort.current = null
        const text = res.text.trim()
        if (!text) {
          void listen(sess)
          return
        }
        await send(sess, text)
      } catch {
        if (session.current !== sess) return
        end('paused', { tone: 'error', text: t('沒能轉成文字，語音對話已暫停') })
      }
    },
    [botId, deps, end, listen, send, t],
  )
  useEffect(() => {
    finishRef.current = finishTurn
  }, [finishTurn])

  const begin = () => {
    if (support !== 'ok') {
      setNote({ tone: 'info', text: support === 'insecure' ? t('語音輸入需要 HTTPS；也可用鍵盤聽寫') : t('這個瀏覽器不支援網頁錄音；可用鍵盤聽寫') })
      return
    }
    unlockSpeech()
    const nav = navigator as Navigator & { wakeLock?: { request: (k: 'screen') => Promise<{ release: () => Promise<void> }> } }
    const sess = ++session.current
    void nav.wakeLock?.request('screen').then(
      (lock) => {
        if (session.current !== sess) {
          void lock.release().catch(() => undefined)
          return
        }
        wake.current = lock
      },
      () => undefined,
    )
    setNote(null)
    setHeard('')
    void listen(sess)
  }

  const interrupt = () => {
    if (phase === 'speaking') deps.stopSpeaking()
  }

  const sendNow = () => {
    if (phase === 'listening') void finishTurn(session.current)
  }

  if (!on || support === 'unsupported') return { button: null, bar: null, active: false }

  const active = phase !== 'off' && phase !== 'paused'
  const label = phase === 'speaking' ? t('打斷朗讀，換我說') : active ? t('結束語音對話') : t('語音對話（說完自動送出、回覆自動念出）')
  const button = (
    <button
      type="button"
      className={`icon-btn voice-btn voice-talk-btn icon-tip${active ? ' talking' : ''}`}
      aria-label={label}
      aria-pressed={active}
      data-tip={label}
      data-k="voice-talk"
      disabled={(disabled || callActive) && !active}
      onMouseDown={(e) => e.preventDefault()}
      onClick={() => {
        if (phase === 'speaking') interrupt()
        else if (active) end('off')
        else begin()
      }}
    >
      {TALK_ICON}
    </button>
  )

  const quit = (
    <button type="button" className="mini-btn" onClick={() => end('off')}>
      {t('結束')}
    </button>
  )
  let body: ReactNode = null
  if (phase === 'listening') {
    body = (
      <>
        <span className="voice-dot" aria-hidden="true" />
        <span className="voice-msg">{t('語音對話：在聽…說完停一下就會自動送出')}</span>
        <button type="button" className="mini-btn primary" onClick={sendNow}>
          {t('現在送出')}
        </button>
        {quit}
      </>
    )
  } else if (phase === 'transcribing') {
    body = (
      <>
        <span className="voice-spin" aria-hidden="true" />
        <span className="voice-msg">{t('正在轉文字…')}</span>
        {quit}
      </>
    )
  } else if (phase === 'waiting') {
    body = (
      <>
        <span className="voice-spin" aria-hidden="true" />
        <span className="voice-msg voice-preview" title={heard}>
          {t('已送出「{text}」，等回覆…', { text: heard })}
        </span>
        {quit}
      </>
    )
  } else if (phase === 'speaking') {
    body = (
      <>
        <span className="voice-msg">{t('正在念回覆')}</span>
        <button type="button" className="mini-btn primary" onClick={interrupt}>
          {t('打斷')}
        </button>
        {quit}
      </>
    )
  } else if (note) {
    body = (
      <>
        <span className="voice-msg">{note.text}</span>
        {phase === 'paused' ? (
          <button type="button" className="mini-btn primary" onClick={begin}>
            {t('繼續語音對話')}
          </button>
        ) : null}
        <button type="button" className="mini-btn voice-dismiss" aria-label={t('關閉')} onClick={() => end('off')}>
          ✕
        </button>
      </>
    )
  }
  const bar = body ? (
    <div className={`voice-bar voice-talk-bar${note?.tone === 'error' && !active ? ' error' : ''}${phase === 'listening' ? ' recording' : ''}`} role="status" aria-live="polite">
      {body}
    </div>
  ) : null
  return { button, bar, active }
}

const TALK_ICON = (
  <svg viewBox="0 0 16 16" width="1em" height="1em" aria-hidden="true">
    <path d="M2 6.5v3M5 4.5v7M8 2.5v11M11 4.5v7M14 6.5v3" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
  </svg>
)
