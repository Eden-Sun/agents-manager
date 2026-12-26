import { useCallback, useEffect, useRef, useState, type ReactNode, type RefObject } from 'react'
import { useT } from '../lib/i18n'
import { transcribeVoice, type Transcribe } from '../api/voice'
import { fetchOpenAiApiSettings, saveOpenAiApiSettings } from '../api/openaiApi'
import { startLiveVoice, type LiveVoiceSession } from '../api/voiceLive'
import { useStore, type DraftKey } from '../store/store'
import { formatElapsed, micFailure, voiceErrorView, spliceDraft, VOICE_MAX_MS, type MicFailure, type VoiceSupport } from '../lib/voiceInput'
import { currentVoiceSupport, startRecorder, type StartRecorder, type VoiceRecorder } from '../lib/voiceRecorder'
import { acquireMic, releaseMic, useMicLock } from '../lib/micLock'
import { cancelTranscription, clearVoiceJob, retryTranscription, startTranscription, useVoiceJob, type VoiceSnap } from './voiceJob'
import { focusQuietly } from '../lib/quietFocus'
import './voiceInput.css'

export type VoiceProviderChoice = 'openai' | 'gemini'

export interface VoiceDeps {
  support: () => VoiceSupport
  startRecorder: StartRecorder
  transcribe: Transcribe
  startLive?: (botId: string, mime: string) => LiveVoiceSession | null
  getProvider?: () => Promise<VoiceProviderChoice | null>
  setProvider?: (provider: VoiceProviderChoice) => Promise<void>
  now: () => number
}

const DEFAULT_DEPS: VoiceDeps = {
  support: currentVoiceSupport,
  startRecorder,
  transcribe: transcribeVoice,
  startLive: startLiveVoice,
  getProvider: async () => (await fetchOpenAiApiSettings())?.voice_input.provider ?? null,
  setProvider: async (provider) => {
    await saveOpenAiApiSettings({ voice_input: { provider } })
  },
  now: () => Date.now(),
}

const LONG_PRESS_MS = 500

type Local =
  | { k: 'idle' }
  | { k: 'starting' }
  | { k: 'recording'; started: number }
  | { k: 'note'; tone: 'info' | 'error'; text: string; https?: boolean }
  | { k: 'inserted'; key: DraftKey; before: string; after: string; model?: string; fallbackReason?: string }

export function useVoiceInput({
  botId,
  draftKey,
  inputRef,
  disabled,
  phone = false,
  deps = DEFAULT_DEPS,
}: {
  botId: string
  draftKey: DraftKey
  inputRef: RefObject<HTMLTextAreaElement | null>
  disabled?: boolean
  phone?: boolean
  deps?: VoiceDeps
}): { button: ReactNode; bar: ReactNode; phase: 'idle' | 'starting' | 'recording' | 'transcribing'; elapsed: string; transcribingAny: boolean } {
  const t = useT()
  const [support] = useState(deps.support)
  const callActive = useMicLock((s) => s.owner === 'call')
  const [now, setNow] = useState(deps.now)
  const job = useVoiceJob((s) => s.job)
  const recorder = useRef<VoiceRecorder | null>(null)
  const liveRef = useRef<LiveVoiceSession | null>(null)
  const snapRef = useRef<VoiceSnap | null>(null)
  const startedRef = useRef(0)
  const stoppingRef = useRef(false)
  const [menuOpen, setMenuOpen] = useState(false)
  const [provider, setProviderState] = useState<VoiceProviderChoice | null>(null)
  const [savingProvider, setSavingProvider] = useState(false)
  const longPressTimer = useRef<ReturnType<typeof setTimeout> | null>(null)
  const longPressedRef = useRef(false)
  const menuWrapRef = useRef<HTMLSpanElement | null>(null)

  const insecureText = t('語音輸入需要 HTTPS；也可用鍵盤聽寫')
  const unsupportedText = t('這個瀏覽器不支援網頁錄音；可用鍵盤聽寫')
  const [local, setLocal] = useState<Local>(() =>
    support === 'insecure' && !httpsHintDismissed() ? { k: 'note', tone: 'info', text: insecureText, https: true } : { k: 'idle' },
  )

  const micText = (f: MicFailure) =>
    f === 'denied'
      ? t('麥克風權限被拒絕：到瀏覽器網址列左側的網站設定，把麥克風改成允許後再試')
      : f === 'no-device'
        ? t('找不到麥克風，接上或啟用後再試')
        : f === 'busy'
          ? t('麥克風被其他程式佔用或無法啟動，關掉佔用它的程式後再試')
          : f === 'unsupported'
            ? unsupportedText
            : t('麥克風沒有啟動，請再試一次')

  const reasonText = (code: string): string | null => {
    switch (code) {
      case 'invalid_voice_upload':
        return t('上傳的錄音格式不對，請重錄一次')
      case 'invalid_request_id':
      case 'request_id_conflict':
        return t('請求編號衝突或不合格，請重錄一次')
      case 'empty_audio':
        return t('錄音是空的，請重錄一次')
      case 'invalid_audio':
        return t('錄音檔損壞或無法辨認，請重錄一次')
      case 'user_only':
        return t('只有管理頁登入的使用者能用語音輸入')
      case 'bot_not_found':
        return t('找不到這個 Bot')
      case 'voice_busy':
      case 'transcription_in_progress':
        return t('上一段語音還在轉文字，等它完成再試')
      case 'transcription_unconfirmed':
        return t('上一次送出後結果不明，為避免重複計費不再重送；請重錄一次')
      case 'transcription_expired':
        return t('轉錄結果已過期（超過 2 分鐘），請重錄一次')
      case 'audio_too_large':
        return t('錄音超過 4 MiB，請縮短後重錄')
      case 'unsupported_audio_format':
        return t('這個瀏覽器錄出的格式不支援，請改用鍵盤聽寫')
      case 'audio_too_long':
        return t('錄音超過 60 秒，請分段錄')
      case 'audio_duration_unverified':
        return t('無法確認錄音長度，請重錄一次')
      case 'transcription_rate_limited':
        return t('語音轉文字暫時限流，稍後再試')
      case 'transcription_no_credits':
        return t('語音轉文字沒有餘額，請儲值後再試')
      case 'transcription_upstream_error':
        return t('轉錄失敗，請再試一次')
      case 'transcription_timeout':
        return t('轉錄逾時，請再試一次')
      case 'transcription_all_providers_failed':
        return t('OpenAI 與 Gemini 都轉錄失敗，請稍後再試')
      case 'voice_disabled':
        return t('語音輸入已在設定中關閉')
      case 'voice_key_unavailable':
        return t('沒有可用的語音轉文字 API key，請到設定填入')
      case 'voice_storage_unavailable':
        return t('daemon 暫時無法處理語音，稍後再試')
      default:
        return null
    }
  }

  const failText = (error: unknown) => {
    const view = voiceErrorView(error)
    if (view.kind === 'daemon-too-old') return t('這個 daemon 版本還不支援語音輸入（等更新後再試）')
    if (view.kind === 'network') return t('沒能轉成文字：{reason}', { reason: t('連線中斷，沒有拿到轉錄結果') })
    const known = view.kind === 'reason' ? reasonText(view.code) : null
    if (known) return t('沒能轉成文字：{reason}', { reason: known })
    return t('轉錄失敗（HTTP {status}）：{reason}', { status: view.status, reason: view.kind === 'reason' ? view.code : view.raw })
  }

  const stopRecording = useCallback(
    async (autoStopped: boolean) => {
      const rec = recorder.current
      const snap = snapRef.current
      if (!rec || !snap || stoppingRef.current) return
      stoppingRef.current = true
      recorder.current = null
      const durationMs = deps.now() - startedRef.current
      try {
        const blob = await rec.stop()
        setLocal({ k: 'idle' })
        if (blob.size === 0) {
          liveRef.current?.cancel()
          liveRef.current = null
          setLocal({ k: 'note', tone: 'info', text: t('沒有錄到聲音') })
          return
        }
        const live = liveRef.current
        liveRef.current = null
        const transcribe: Transcribe = async (botID, audio, requestId, signal, durMs) => {
          const streamed = live ? await live.finish(requestId, durMs, signal) : null
          if (streamed?.transcript) return streamed.transcript
          const batch = await deps.transcribe(botID, audio, requestId, signal, durMs)
          return streamed?.fallbackReason ? { ...batch, fallbackReason: batch.fallbackReason ?? streamed.fallbackReason } : batch
        }
        startTranscription(snap, blob, transcribe, autoStopped, durationMs > 0 ? durationMs : undefined)
      } finally {
        stoppingRef.current = false
        releaseMic('input')
      }
    },
    [deps.transcribe, t],
  )

  const cancelRecording = useCallback(() => {
    recorder.current?.cancel()
    recorder.current = null
    liveRef.current?.cancel()
    liveRef.current = null
    releaseMic('input')
    setLocal({ k: 'idle' })
  }, [])

  const mounted = useRef(true)
  useEffect(() => {
    mounted.current = true
    return () => {
      mounted.current = false
    }
  }, [])

  useEffect(() => () => {
    recorder.current?.cancel()
    recorder.current = null
    liveRef.current?.cancel()
    liveRef.current = null
    releaseMic('input')
  }, [])

  const recording = local.k === 'recording'
  useEffect(() => {
    if (!recording) return
    const id = setInterval(() => {
      const n = deps.now()
      setNow(n)
      if (n - startedRef.current >= VOICE_MAX_MS) void stopRecording(true)
    }, 250)
    return () => clearInterval(id)
  }, [recording, deps, stopRecording])

  const insert = useCallback(
    (text: string, at: { start: number; end: number } | null, model?: string, fallbackReason?: string) => {
      const state = useStore.getState()
      const cur = state.drafts[draftKey] ?? ''
      const el = inputRef.current
      const sel = at ?? (el ? { start: el.selectionStart, end: el.selectionEnd } : { start: cur.length, end: cur.length })
      let after: string | null = null
      if (el && !el.disabled && el.value === cur) {
        focusQuietly(el)
        el.setSelectionRange(sel.start, sel.end)
        if (typeof document.execCommand === 'function' && document.execCommand('insertText', false, text)) {
          after = useStore.getState().drafts[draftKey] ?? el.value
          if (after === cur) after = null
        }
      }
      if (after === null) {
        const next = spliceDraft(cur, sel.start, sel.end, text)
        state.setDraft(draftKey, next.text)
        state.setDraftCursor(draftKey, next.cursor)
        after = next.text
        requestAnimationFrame(() => {
          const node = inputRef.current
          if (!node) return
          focusQuietly(node)
          node.setSelectionRange(next.cursor, next.cursor)
        })
      }
      setLocal({ k: 'inserted', key: draftKey, before: cur, after, model, fallbackReason })
    },
    [draftKey, inputRef],
  )

  useEffect(() => {
    if (job?.phase !== 'result') return
    if (!job.text) {
      clearVoiceJob()
      setLocal({ k: 'note', tone: 'info', text: t('沒有辨識到語音') })
      return
    }
    const untouched = job.snap.botId === botId && (useStore.getState().drafts[job.snap.key] ?? '') === job.snap.text
    if (!untouched) return
    clearVoiceJob()
    insert(job.text, { start: job.snap.start, end: job.snap.end }, job.model, job.fallbackReason)
  }, [job, botId, insert, t])

  const insertedKey = local.k === 'inserted' ? local.key : null
  const insertedAfter = local.k === 'inserted' ? local.after : null
  useEffect(() => {
    if (!insertedKey) return
    return useStore.subscribe((s) => {
      if ((s.drafts[insertedKey] ?? '') !== insertedAfter) setLocal({ k: 'idle' })
    })
  }, [insertedKey, insertedAfter])

  const undo = () => {
    if (local.k !== 'inserted') return
    const state = useStore.getState()
    if ((state.drafts[local.key] ?? '') === local.after) state.setDraft(local.key, local.before)
    setLocal({ k: 'idle' })
    focusQuietly(inputRef.current)
  }

  const begin = async () => {
    if (support !== 'ok') {
      setLocal({ k: 'note', tone: 'info', text: support === 'insecure' ? insecureText : unsupportedText })
      return
    }
    if (job?.phase === 'transcribing') return
    if (!acquireMic('input', cancelRecording)) {
      setLocal({ k: 'note', tone: 'info', text: t('語音通話進行中，無法同時使用語音輸入') })
      return
    }
    const el = inputRef.current
    const text = useStore.getState().drafts[draftKey] ?? ''
    const start = el && el.value === text ? el.selectionStart : text.length
    const end = el && el.value === text ? el.selectionEnd : text.length
    snapRef.current = { botId, key: draftKey, text, start, end }
    if (job) clearVoiceJob()
    setLocal({ k: 'starting' })
    try {
      const rec = await deps.startRecorder(
        () => {
          recorder.current = null
          liveRef.current?.cancel()
          liveRef.current = null
          releaseMic('input')
          setLocal({ k: 'note', tone: 'error', text: t('錄音被中斷（來電、鎖屏或麥克風拔除），這段沒有送出') })
        },
        (chunk) => liveRef.current?.send(chunk),
      )
      if (!mounted.current) {
        rec.cancel()
        releaseMic('input')
        return
      }
      recorder.current = rec
      liveRef.current = rec.liveMime && deps.startLive ? deps.startLive(botId, rec.liveMime) : null
      const started = deps.now()
      startedRef.current = started
      setNow(started)
      setLocal({ k: 'recording', started })
    } catch (e) {
      releaseMic('input')
      setLocal({ k: 'note', tone: 'error', text: micText(micFailure(e)) })
    }
  }

  const clearLongPress = useCallback(() => {
    if (longPressTimer.current) {
      clearTimeout(longPressTimer.current)
      longPressTimer.current = null
    }
  }, [])

  const openProviderMenu = useCallback(() => {
    if (recording || job?.phase === 'transcribing' || local.k === 'starting') return
    setMenuOpen(true)
    void deps.getProvider?.().then((p) => {
      if (p) setProviderState(p)
    }).catch(() => {})
  }, [deps, job?.phase, local.k, recording])

  const chooseProvider = useCallback(
    async (next: VoiceProviderChoice) => {
      if (savingProvider) return
      setSavingProvider(true)
      try {
        await deps.setProvider?.(next)
        setProviderState(next)
        setMenuOpen(false)
        setLocal({
          k: 'note',
          tone: 'info',
          text: next === 'gemini' ? t('已切換語音模型為 Gemini') : t('已切換語音模型為 OpenAI'),
        })
      } catch {
        setMenuOpen(false)
        setLocal({ k: 'note', tone: 'error', text: t('切換語音模型失敗，請稍後再試') })
      } finally {
        setSavingProvider(false)
      }
    },
    [deps, savingProvider, t],
  )

  useEffect(() => {
    if (!menuOpen) return
    const onDown = (e: PointerEvent) => {
      if (menuWrapRef.current && !menuWrapRef.current.contains(e.target as Node)) setMenuOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMenuOpen(false)
    }
    document.addEventListener('pointerdown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('pointerdown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [menuOpen])

  useEffect(() => () => clearLongPress(), [clearLongPress])

  const transcribing = job?.phase === 'transcribing'
  const unavailable = support !== 'ok'
  const label = recording ? t('停止並轉文字') : unavailable ? (support === 'insecure' ? insecureText : unsupportedText) : t('語音輸入')

  const button = (
    <span className="voice-btn-wrap" ref={menuWrapRef}>
      <button
        type="button"
        className={`icon-btn voice-btn icon-tip${recording ? ' recording' : ''}${unavailable ? ' unavailable' : ''}`}
        aria-label={label}
        aria-pressed={recording}
        aria-disabled={unavailable || undefined}
        aria-haspopup={phone ? undefined : 'menu'}
        aria-expanded={phone ? undefined : menuOpen}
        data-tip={label}
        disabled={disabled || transcribing || local.k === 'starting' || callActive}
        onMouseDown={(e) => e.preventDefault()}
        onPointerDown={(e) => {
          if (phone || e.button !== 0 || disabled || transcribing || local.k === 'starting' || recording) return
          longPressedRef.current = false
          clearLongPress()
          longPressTimer.current = setTimeout(() => {
            longPressTimer.current = null
            longPressedRef.current = true
            openProviderMenu()
          }, LONG_PRESS_MS)
        }}
        onPointerUp={clearLongPress}
        onPointerLeave={clearLongPress}
        onPointerCancel={clearLongPress}
        onContextMenu={(e) => {
          if (disabled || transcribing || local.k === 'starting' || recording) return
          e.preventDefault()
          clearLongPress()
          if (!phone) openProviderMenu()
        }}
        onKeyDown={(e) => {
          if (e.key === 'Enter') e.stopPropagation()
        }}
        onClick={(e) => {
          if ((e.target as HTMLElement).closest('.voice-btn-caret')) {
            if (menuOpen) setMenuOpen(false)
            else openProviderMenu()
            return
          }
          if (longPressedRef.current) {
            longPressedRef.current = false
            return
          }
          if (menuOpen) {
            setMenuOpen(false)
            return
          }
          if (recording) void stopRecording(false)
          else void begin()
        }}
      >
        {recording ? STOP_ICON : MIC_ICON}
        {recording || phone ? null : <span className="voice-btn-caret" aria-hidden="true">▾</span>}
      </button>
      {menuOpen && !phone ? (
        <div className="voice-provider-menu" role="menu" aria-label={t('選擇語音模型')}>
          <button
            type="button"
            role="menuitemradio"
            aria-checked={provider === 'openai'}
            className={`voice-provider-item${provider === 'openai' ? ' active' : ''}`}
            disabled={savingProvider}
            onClick={() => void chooseProvider('openai')}
          >
            <span>OpenAI (gpt-transcribe)</span>
            {provider === 'openai' ? <span className="voice-provider-check">✓</span> : null}
          </button>
          <button
            type="button"
            role="menuitemradio"
            aria-checked={provider === 'gemini'}
            className={`voice-provider-item${provider === 'gemini' ? ' active' : ''}`}
            disabled={savingProvider}
            onClick={() => void chooseProvider('gemini')}
          >
            <span>Gemini (gemini-4-hydrogen)</span>
            {provider === 'gemini' ? <span className="voice-provider-check">✓</span> : null}
          </button>
        </div>
      ) : null}
    </span>
  )

  const dismiss = (onClick: () => void) => (
    <button type="button" className="mini-btn voice-dismiss" aria-label={t('關閉')} onClick={onClick}>
      ✕
    </button>
  )

  let bar: ReactNode = null
  if (local.k === 'starting') {
    bar = <span className="voice-msg">{t('正在開啟麥克風…')}</span>
  } else if (recording) {
    bar = (
      <>
        <span className="voice-dot" aria-hidden="true" />
        <span className="voice-msg">
          {t('錄音中 {elapsed} / {max}', { elapsed: formatElapsed(now - local.started), max: formatElapsed(VOICE_MAX_MS) })}
        </span>
        <button type="button" className="mini-btn primary" onClick={() => void stopRecording(false)}>
          {t('停止並轉文字')}
        </button>
        <button type="button" className="mini-btn" onClick={cancelRecording}>
          {t('取消')}
        </button>
      </>
    )
  } else if (job?.phase === 'transcribing') {
    bar = (
      <>
        <span className="voice-spin" aria-hidden="true" />
        <span className="voice-msg">{job.autoStopped ? t('已到 60 秒上限，自動停止；正在轉文字…') : t('正在轉文字…')}</span>
        <button type="button" className="mini-btn" title={t('不等結果了；已送出的錄音可能仍會計費')} onClick={cancelTranscription}>
          {t('取消')}
        </button>
      </>
    )
  } else if (job?.phase === 'failed') {
    bar = (
      <>
        <span className="voice-msg">{failText(job.error)}</span>
        {job.retry ? (
          <button type="button" className="mini-btn" onClick={retryTranscription}>
            {job.retry === 'same' ? t('重試') : t('再轉一次（可能再計費）')}
          </button>
        ) : null}
        {dismiss(clearVoiceJob)}
      </>
    )
  } else if (job?.phase === 'result' && job.text) {
    bar = (
      <>
        <span className="voice-msg voice-preview" title={job.text}>
          {t('轉錄完成：{text}', { text: job.text })}
          {job.model ? ` · ${job.model}` : ''}
        </span>
        <button
          type="button"
          className="mini-btn primary"
          onClick={() => {
            clearVoiceJob()
            insert(job.text, null, job.model)
          }}
        >
          {t('插入轉錄文字')}
        </button>
        {dismiss(clearVoiceJob)}
      </>
    )
  } else if (local.k === 'note') {
    bar = (
      <>
        <span className="voice-msg">{local.text}</span>
        {dismiss(() => {
          if (local.https) dismissHttpsHint()
          setLocal({ k: 'idle' })
        })}
      </>
    )
  } else if (local.k === 'inserted') {
    bar = (
      <>
        <span className="voice-msg">{local.model ? `${t('已插入轉錄文字')} · ${local.model}` : t('已插入轉錄文字')}{local.fallbackReason ? t('（Live 失敗：{reason}）', { reason: local.fallbackReason }) : ''}</span>
        <button type="button" className="mini-btn" onClick={undo}>
          {t('復原')}
        </button>
        {dismiss(() => setLocal({ k: 'idle' }))}
      </>
    )
  }

  const tone = local.k === 'note' ? local.tone : job?.phase === 'failed' && !recording ? 'error' : 'info'
  return {
    button,
    phase: recording ? 'recording' : local.k === 'starting' ? 'starting' : transcribing && job?.snap.botId === botId ? 'transcribing' : 'idle',
    elapsed: recording ? formatElapsed(now - local.started) : '',
    transcribingAny: transcribing,
    bar: (
      <div className={`voice-bar${bar ? '' : ' empty'}${tone === 'error' ? ' error' : ''}${recording ? ' recording' : ''}`} role="status" aria-live="polite">
        {bar}
      </div>
    ),
  }
}

const HTTPS_HINT_KEY = 'am.voiceHttpsHintDismissed'

function httpsHintDismissed(): boolean {
  try {
    return localStorage.getItem(HTTPS_HINT_KEY) === '1'
  } catch {
    return false
  }
}

function dismissHttpsHint() {
  try {
    localStorage.setItem(HTTPS_HINT_KEY, '1')
  } catch {
    return
  }
}

const MIC_ICON = (
  <svg viewBox="0 0 16 16" width="1em" height="1em" aria-hidden="true">
    <rect x="5.5" y="1.75" width="5" height="8" rx="2.5" fill="none" stroke="currentColor" strokeWidth="1.5" />
    <path d="M3.25 7.5a4.75 4.75 0 0 0 9.5 0M8 12.25v2" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" />
  </svg>
)

const STOP_ICON = (
  <svg viewBox="0 0 16 16" width="1em" height="1em" aria-hidden="true">
    <rect x="4" y="4" width="8" height="8" rx="1.5" fill="currentColor" />
  </svg>
)
