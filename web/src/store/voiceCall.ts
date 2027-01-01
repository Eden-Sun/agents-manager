import { create } from 'zustand'
import { connectVoiceCall, fetchVoiceCallHold, hangupVoiceCallById, type VoiceCallCallbacks, type VoiceCallConnection, type VoiceCallHoldStatus, type VoiceCallServerState } from '../api/voiceCall'
import { acquireCallMic, MicSuperseded, releaseCallMic, resetCallMicForTest } from '../lib/callMic'
import { acquireMic, releaseMic } from '../lib/micLock'
import { startBrowserCallAudio, type StartCallAudio, type VoiceCallAudio } from '../lib/voiceCallAudio'
import { clearCallIntent, readCallIntent, writeCallIntent } from '../lib/voiceCallIntent'
import { currentVoiceSupport } from '../lib/voiceRecorder'
import { micFailure, type VoiceSupport } from '../lib/voiceInput'
import { createCallGreeting } from './voiceCallGreet'
import { clearCallCaptions, noteCallCaption } from './callCaptions'
import { createPlayedReport } from './voiceCallPlayed'
import { MOCK_MODE } from '../api'

export type VoiceCallPhase = 'idle' | VoiceCallServerState | 'held' | 'ending' | 'ended'

export interface VoiceCallStoreState {
  botId: string | null
  botName: string | null
  callId: string | null
  phase: VoiceCallPhase
  muted: boolean
  attention: boolean
  toolsBlocked: boolean
  greetHint: boolean
  endingSoonSecs: number | null
  endedReason: string | null
  endedDetail: string | null
  stillRecording: boolean
  macInput: 'other' | 'none' | null
  startedAt: number | null
  holdUntil: number | null
  holdPrompt: boolean
  holdAway: boolean
  holdRetry: 'network' | 'mic' | null
  audioGesture: boolean
  endingFailed: boolean
  attachedElsewhere: boolean
  sheetOpen: boolean
  notReadyBotId: string | null
}

const INITIAL: VoiceCallStoreState = {
  botId: null,
  botName: null,
  callId: null,
  phase: 'idle',
  muted: false,
  attention: false,
  toolsBlocked: false,
  greetHint: false,
  endingSoonSecs: null,
  endedReason: null,
  endedDetail: null,
  stillRecording: false,
  macInput: null,
  startedAt: null,
  holdUntil: null,
  holdPrompt: false,
  holdAway: false,
  holdRetry: null,
  audioGesture: false,
  endingFailed: false,
  attachedElsewhere: false,
  sheetOpen: false,
  notReadyBotId: null,
}

export const useVoiceCallStore = create<VoiceCallStoreState>(() => ({ ...INITIAL }))

export const VOICE_CALL_HOLD_LIMIT_MS = 10 * 60_000
export const VOICE_CALL_ATTACH_WINDOW_MS = 20_000
const ATTACH_CHECK_BUDGET = 10
const MAX_RESUME_FAILS = 5
const ENDING_AUTO_TRIES = 5
const DEADLINE_SLACK_MS = 50

export interface VoiceCallRuntimeDeps {
  support: () => VoiceSupport
  startAudio: StartCallAudio
  connect: typeof connectVoiceCall
  now: () => number
  monotonic: () => number
  foreground: () => boolean
  holdStatus: (botId: string, callId: string) => Promise<VoiceCallHoldStatus | 'gone'>
  hangupById: (botId: string, callId: string) => Promise<'ok' | 'gone'>
  holdRetryMs: number
  endingRetryMs: number
}

const startMockAudio: StartCallAudio = async () => ({
  play() {},
  stop() {},
})

const DEFAULT_RUNTIME: VoiceCallRuntimeDeps = {
  support: currentVoiceSupport,
  startAudio: MOCK_MODE ? startMockAudio : startBrowserCallAudio,
  connect: connectVoiceCall,
  now: () => Date.now(),
  monotonic: () => performance.now(),
  foreground: () => typeof document === 'undefined' || document.visibilityState !== 'hidden',
  holdStatus: fetchVoiceCallHold,
  hangupById: hangupVoiceCallById,
  holdRetryMs: 2_000,
  endingRetryMs: 3_000,
}

let runtimeDeps: VoiceCallRuntimeDeps = DEFAULT_RUNTIME
let activeConn: VoiceCallConnection | null = null
let activeAudio: VoiceCallAudio | null = null
let activeGen = 0
let established = false
const greeting = createCallGreeting(
  () => activeAudio?.connected?.(),
  (greetHint) => {
    if (useVoiceCallStore.getState().greetHint !== greetHint) useVoiceCallStore.setState({ greetHint })
  },
)
const played = createPlayedReport(
  () => runtimeDeps.monotonic(),
  (ms) => {
    if (runtimeDeps.foreground() && !useVoiceCallStore.getState().muted) activeConn?.played?.(ms)
  },
)
let lineAudio = false
let pendingBackgroundHold = false
let resumeBusy = false
let statusBusy = false
let refreshQueued = false
let unmuteUnconfirmed = false
let storageUntrusted = false
let statusTries = 0
let resumeFails = 0
let endingBusy = false
let endingAutoTries = 0
let endingThen: string | null = null
let retryTimer: ReturnType<typeof setTimeout> | null = null
let deadlineTimer: ReturnType<typeof setTimeout> | null = null
let endingTimer: ReturnType<typeof setTimeout> | null = null
let pendingStart: { gen: number; pressedAt: number; resolve: (ms: number) => void; reject: () => void } | null = null

function settleStart(gen: number, ok: boolean): void {
  if (pendingStart?.gen !== gen) return
  const p = pendingStart
  pendingStart = null
  if (ok) p.resolve(runtimeDeps.now() - p.pressedAt)
  else p.reject()
}

function failPendingStart(gen?: number): void {
  if (gen !== undefined && pendingStart?.gen !== gen) return
  const p = pendingStart
  pendingStart = null
  p?.reject()
}

export function setVoiceCallDepsForTest(deps: Partial<VoiceCallRuntimeDeps> | null): void {
  runtimeDeps = deps ? { ...DEFAULT_RUNTIME, ...deps } : DEFAULT_RUNTIME
}

export function isVoiceCallLive(phase: VoiceCallPhase): boolean {
  return phase !== 'idle' && phase !== 'ended'
}

function dropMedia(): void {
  lineAudio = false
  played.forget()
  greeting.reset()
  activeAudio = null
  releaseCallMic()
  releaseMic('call')
}

function clearRetry(): void {
  if (retryTimer) clearTimeout(retryTimer)
  retryTimer = null
}

function clearDeadline(): void {
  if (deadlineTimer) clearTimeout(deadlineTimer)
  deadlineTimer = null
}

function clearEndingTimer(): void {
  if (endingTimer) clearTimeout(endingTimer)
  endingTimer = null
}

function scheduleDeadline(): void {
  clearDeadline()
  const until = useVoiceCallStore.getState().holdUntil
  if (until === null) return
  deadlineTimer = setTimeout(() => {
    deadlineTimer = null
    if (useVoiceCallStore.getState().phase === 'held') void refreshHold()
  }, Math.max(0, until - runtimeDeps.now()) + DEADLINE_SLACK_MS)
}

function persistIntent(ending = false): void {
  const cur = useVoiceCallStore.getState()
  if (!cur.botId || !cur.callId) return
  writeCallIntent({ bot_id: cur.botId, call_id: cur.callId, muted: cur.muted, ending })
}

function isMicOpenTimeout(e: unknown): boolean {
  return e instanceof Error && e.message === 'mic_timeout'
}

function micEndReason(e: unknown): string {
  const fail = micFailure(e)
  return fail === 'denied'
    ? 'mic_denied'
    : fail === 'no-device'
      ? 'mic_no_device'
      : fail === 'busy'
        ? 'mic_busy'
        : fail === 'unsupported'
          ? 'mic_unsupported'
          : 'audio_failed'
}

function endCall(reason: string, detail: string | null, extra: Partial<VoiceCallStoreState> = {}): void {
  failPendingStart()
  clearRetry()
  clearDeadline()
  clearEndingTimer()
  pendingBackgroundHold = false
  endingThen = null
  unmuteUnconfirmed = false
  storageUntrusted = false
  clearCallIntent()
  useVoiceCallStore.setState({
    phase: 'ended',
    endedReason: reason,
    endedDetail: detail,
    holdUntil: null,
    holdPrompt: false,
    holdAway: false,
    holdRetry: null,
    audioGesture: false,
    endingFailed: false,
    attachedElsewhere: false,
    sheetOpen: true,
    ...extra,
  })
}

function enterHeld(retryReason: 'network' | 'mic' = 'network'): void {
  const cur = useVoiceCallStore.getState()
  if (!cur.botId || !cur.callId) {
    endCall('phone_lost', null)
    return
  }
  activeGen++
  activeConn = null
  pendingBackgroundHold = false
  dropMedia()
  const exhausted = runtimeDeps.foreground() && resumeFails >= MAX_RESUME_FAILS
  useVoiceCallStore.setState({
    phase: 'held',
    holdUntil: runtimeDeps.now() + VOICE_CALL_HOLD_LIMIT_MS,
    holdPrompt: false,
    holdAway: false,
    holdRetry: exhausted ? retryReason : null,
    audioGesture: false,
    attachedElsewhere: false,
  })
  persistIntent()
  scheduleDeadline()
  if (!runtimeDeps.foreground() || exhausted) return
  resumeFails += 1
  void refreshHold()
}

function enterAttachedElsewhere(): void {
  const cur = useVoiceCallStore.getState()
  if (!cur.botId || !cur.callId) {
    endCall('call_gone', null)
    return
  }
  clearRetry()
  useVoiceCallStore.setState({
    phase: 'held',
    holdPrompt: false,
    holdAway: false,
    audioGesture: false,
    attachedElsewhere: true,
    sheetOpen: true,
  })
  scheduleDeadline()
}

function scheduleHoldRetry(): void {
  clearRetry()
  retryTimer = setTimeout(() => void refreshHold(), runtimeDeps.holdRetryMs)
}

function flushRefresh(): void {
  if (!refreshQueued) return
  refreshQueued = false
  if (useVoiceCallStore.getState().phase === 'held') void refreshHold()
}

async function refreshHold(): Promise<void> {
  const cur0 = useVoiceCallStore.getState()
  if (cur0.phase !== 'held' || !cur0.botId || !cur0.callId) return
  if (statusBusy || resumeBusy) {
    refreshQueued = true
    return
  }
  const { botId, callId } = cur0
  clearRetry()
  statusBusy = true
  let auto = false
  try {
    const st = await runtimeDeps.holdStatus(botId, callId)
    const cur = useVoiceCallStore.getState()
    if (cur.phase !== 'held' || cur.callId !== callId) return
    const past = cur.holdUntil !== null && runtimeDeps.now() >= cur.holdUntil
    if (st === 'gone') {
      endCall(past ? 'hold_expired' : 'call_gone', null)
      return
    }
    if (st.muted === false) unmuteUnconfirmed = false
    if (!st.held) {
      if (cur.attachedElsewhere) return
      if (past) {
        endCall('hold_expired', null)
        return
      }
      statusTries += 1
      if (statusTries <= ATTACH_CHECK_BUDGET) scheduleHoldRetry()
      else enterAttachedElsewhere()
      return
    }
    if (st.remainingSeconds <= 0) {
      endCall('hold_expired', null)
      return
    }
    statusTries = 0
    const muted = unmuteUnconfirmed ? cur.muted : cur.muted || st.muted === true
    const ask = st.confirmationRequired || storageUntrusted
    useVoiceCallStore.setState({
      muted,
      attachedElsewhere: false,
      holdUntil: runtimeDeps.now() + st.remainingSeconds * 1000,
      holdPrompt: ask,
      holdAway: st.confirmationRequired,
      sheetOpen: ask && !cur.holdPrompt ? true : cur.sheetOpen,
    })
    persistIntent()
    scheduleDeadline()
    auto = !ask && runtimeDeps.foreground()
  } catch {
    const cur = useVoiceCallStore.getState()
    if (cur.phase !== 'held' || cur.callId !== callId) return
    if (cur.holdUntil !== null && runtimeDeps.now() >= cur.holdUntil) {
      endCall('hold_expired', null)
      return
    }
    statusTries += 1
    if (statusTries <= ATTACH_CHECK_BUDGET) scheduleHoldRetry()
    else scheduleDeadline()
  } finally {
    statusBusy = false
    if (auto) void resumeHeldVoiceCall(false)
    else flushRefresh()
  }
}

function callbacksFor(gen: number, botId: string, botName: string): VoiceCallCallbacks {
  return {
    onState(msg) {
      if (activeGen !== gen) return
      statusTries = 0
      resumeFails = 0
      if (!msg.muted && !msg.mutePending) unmuteUnconfirmed = false
      clearDeadline()
      useVoiceCallStore.setState((s) => ({
        callId: msg.call_id || s.callId,
        phase: msg.state,
        muted: msg.muted,
        attention: msg.attention,
        holdUntil: null,
        holdPrompt: false,
        holdAway: false,
        holdRetry: null,
        attachedElsewhere: false,
      }))
      persistIntent()
      if (!established && (msg.state === 'listening' || msg.state === 'speaking')) {
        established = true
        if (pendingBackgroundHold || !runtimeDeps.foreground()) {
          pendingBackgroundHold = false
          holdVoiceCallForBackground()
          return
        }
        greeting.established(msg)
      } else if (established) {
        greeting.state(msg)
      }
    },
    onNotice(msg) {
      if (activeGen !== gen) return
      if (msg.code === 'line_start' || msg.code === 'line_end') {
        lineAudio = msg.code === 'line_start'
        if (lineAudio) greeting.line()
      } else if (msg.code === 'ending_soon') {
        useVoiceCallStore.setState({ endingSoonSecs: msg.seconds ?? 60 })
      } else if (msg.code === 'tools_blocked') {
        useVoiceCallStore.setState({ toolsBlocked: true })
      }
    },
    onSaid(msg) {
      if (activeGen !== gen) return
      noteCallCaption(msg)
    },
    onDetached() {
      if (activeGen !== gen) return
      activeConn = null
      if (!established) {
        activeGen++
        dropMedia()
        endCall('phone_lost', null)
        return
      }
      enterHeld()
    },
    onAudio(frame) {
      if (activeGen !== gen) return
      const scheduled = activeAudio?.play(frame)
      if (lineAudio) return
      played.frame(frame, scheduled, runtimeDeps.foreground())
      greeting.audio(frame)
    },
    onEnded(msg) {
      if (activeGen !== gen) return
      if (msg.reason === 'confirmation_required') {
        activeConn = null
        enterHeld()
        return
      }
      if (msg.reason === 'call_attached') {
        activeGen++
        activeConn = null
        dropMedia()
        enterAttachedElsewhere()
        return
      }
      activeGen++
      dropMedia()
      activeConn = null
      endCall(msg.reason, msg.detail ?? null, {
        stillRecording: msg.stillRecording === true,
        macInput: msg.input ?? null,
      })
    },
    onStillRecording() {
      if (isVoiceCallLive(useVoiceCallStore.getState().phase)) return
      clearCallIntent()
      useVoiceCallStore.setState({ ...INITIAL, botId, botName, phase: 'ended', endedReason: 'hangup', stillRecording: true, sheetOpen: true })
    },
  }
}

function onAudioInterrupt(gen: number): void {
  if (activeGen !== gen) return
  if (established) {
    holdVoiceCallForBackground()
    return
  }
  const conn = activeConn
  activeGen++
  dropMedia()
  activeConn = null
  conn?.hangup()
  endCall('audio_failed', null)
}

function openMedia(gen: number): Promise<VoiceCallAudio> {
  return acquireCallMic(runtimeDeps.startAudio, {
    onFrame: (frame) => {
      if (activeGen === gen && runtimeDeps.foreground()) activeConn?.sendAudio(frame)
    },
    onInterrupt: () => onAudioInterrupt(gen),
  })
}

function restartMedia(): void {
  const gen = activeGen
  acquireMic('call', () => {
    if (activeGen === gen) hangupVoiceCall()
  })
  openMedia(gen).then(
    (audio) => {
      if (activeGen !== gen) {
        audio.stop()
        return
      }
      if (!runtimeDeps.foreground()) {
        dropMedia()
        pendingBackgroundHold = true
        settleStart(gen, true)
        return
      }
      activeAudio = audio
      settleStart(gen, true)
    },
    (e: unknown) => {
      if (e instanceof MicSuperseded || activeGen !== gen) return
      if (isMicOpenTimeout(e) && useVoiceCallStore.getState().callId) {
        failPendingStart()
        const conn = activeConn
        activeConn = null
        conn?.hold()
        resumeFails = MAX_RESUME_FAILS
        enterHeld('mic')
        return
      }
      const conn = activeConn
      activeGen++
      activeConn = null
      conn?.close()
      dropMedia()
      endCall(micEndReason(e), null)
    },
  )
}

export async function startVoiceCall(botId: string, botName: string): Promise<void> {
  const cur = useVoiceCallStore.getState()
  if (isVoiceCallLive(cur.phase)) {
    if (cur.botId === botId) {
      useVoiceCallStore.setState({ sheetOpen: true })
    }
    return
  }

  const support = runtimeDeps.support()
  if (support === 'insecure' || support === 'unsupported') {
    useVoiceCallStore.setState({
      ...INITIAL,
      botId,
      botName,
      phase: 'ended',
      endedReason: support === 'insecure' ? 'mic_insecure' : 'mic_unsupported',
      sheetOpen: true,
    })
    return
  }

  const gen = ++activeGen
  established = false
  greeting.reset()
  pendingBackgroundHold = false
  endingThen = null
  clearCallIntent()
  clearCallCaptions()
  unmuteUnconfirmed = false
  storageUntrusted = false
  acquireMic('call', () => {
    if (activeGen === gen) hangupVoiceCall()
  })

  useVoiceCallStore.setState({
    ...INITIAL,
    botId,
    botName,
    phase: 'connecting',
    startedAt: runtimeDeps.now(),
    sheetOpen: true,
  })

  failPendingStart()
  const pressedAt = runtimeDeps.now()
  played.begin(runtimeDeps.monotonic())
  const micReady = new Promise<number>((resolve, reject) => {
    pendingStart = { gen, pressedAt, resolve, reject: () => reject(new Error('microphone')) }
  })
  micReady.catch(() => undefined)

  activeConn = runtimeDeps.connect(botId, callbacksFor(gen, botId, botName), undefined, micReady)

  let audio: VoiceCallAudio
  try {
    audio = await openMedia(gen)
  } catch (e) {
    if (activeGen === gen && e instanceof MicSuperseded) return
    failPendingStart(gen)
    if (activeGen !== gen || e instanceof MicSuperseded) return
    activeConn?.close()
    activeConn = null
    releaseMic('call')
    endCall(micEndReason(e), null)
    return
  }

  if (activeGen !== gen) {
    audio.stop()
    failPendingStart(gen)
    return
  }
  if (!runtimeDeps.foreground()) {
    dropMedia()
    pendingBackgroundHold = true
    settleStart(gen, true)
    return
  }
  activeAudio = audio
  settleStart(gen, true)
}

export async function resumeHeldVoiceCall(confirm: boolean): Promise<void> {
  const cur = useVoiceCallStore.getState()
  const { botId, callId, muted } = cur
  if (cur.phase !== 'held' || !botId || !callId || cur.attachedElsewhere || resumeBusy) return
  const botName = cur.botName ?? botId
  resumeBusy = true
  storageUntrusted = false
  clearRetry()
  clearDeadline()
  try {
    const gen = ++activeGen
    acquireMic('call', () => {
      if (activeGen === gen) hangupVoiceCall()
    })
    useVoiceCallStore.setState({ phase: 'connecting', holdPrompt: false, holdAway: false, holdRetry: null, audioGesture: false })
    persistIntent()
    activeConn = runtimeDeps.connect(botId, callbacksFor(gen, botId, botName), undefined, undefined, { callId, confirm, muted, ...(unmuteUnconfirmed ? { unmute: true } : {}) })

    let audio: VoiceCallAudio
    try {
      audio = await openMedia(gen)
    } catch (e) {
      if (activeGen !== gen || e instanceof MicSuperseded) return
      const conn = activeConn
      if (isMicOpenTimeout(e)) {
        activeConn = null
        conn?.hold()
        resumeFails = MAX_RESUME_FAILS
        enterHeld('mic')
        return
      }
      activeGen++
      activeConn = null
      conn?.close()
      releaseMic('call')
      beginEnding(micEndReason(e))
      return
    }

    if (activeGen !== gen) return
    activeAudio = audio
    const running = audio.ready ? await audio.ready() : true
    if (activeGen !== gen) return
    if (!running) useVoiceCallStore.setState({ audioGesture: true, sheetOpen: true })
  } finally {
    resumeBusy = false
    flushRefresh()
  }
}

export async function restoreVoiceCallAudio(): Promise<void> {
  const audio = activeAudio
  if (!audio?.ready) return
  if (await audio.ready()) useVoiceCallStore.setState({ audioGesture: false })
}

export function holdVoiceCallForBackground(): void {
  const cur = useVoiceCallStore.getState()
  if (!isVoiceCallLive(cur.phase) || cur.phase === 'held' || cur.phase === 'ending' || !established || !activeConn) return
  const conn = activeConn
  activeConn = null
  conn.hold()
  enterHeld()
}

export function recheckVoiceCall(): void {
  const cur = useVoiceCallStore.getState()
  if (cur.phase === 'held') {
    resumeFails = 0
    statusTries = 0
    useVoiceCallStore.setState({ holdRetry: null })
    void refreshHold()
    return
  }
  if (cur.phase === 'ending') {
    endingAutoTries = 0
    clearEndingTimer()
    void attemptEnding()
  }
}

export function handleVoiceCallVisibility(visible: boolean): void {
  const cur = useVoiceCallStore.getState()
  if (!visible) {
    if (!isVoiceCallLive(cur.phase) || cur.phase === 'held' || cur.phase === 'ending') return
    if (established) {
      holdVoiceCallForBackground()
      return
    }
    pendingBackgroundHold = true
    dropMedia()
    return
  }
  recheckVoiceCall()
  if (pendingBackgroundHold && activeConn && isVoiceCallLive(cur.phase) && cur.phase !== 'ending') {
    pendingBackgroundHold = false
    restartMedia()
  }
}

export function restoreHeldVoiceCall(): void {
  const saved = readCallIntent()
  if (!saved || isVoiceCallLive(useVoiceCallStore.getState().phase)) return
  established = true
  pendingBackgroundHold = false
  activeGen++
  statusTries = 0
  resumeFails = 0
  endingAutoTries = 0
  endingThen = null
  if (saved.ending) {
    useVoiceCallStore.setState({ ...INITIAL, botId: saved.bot_id, callId: saved.call_id, muted: saved.muted, phase: 'ending', sheetOpen: true })
    void attemptEnding()
    return
  }
  storageUntrusted = !writeCallIntent(saved)
  useVoiceCallStore.setState({ ...INITIAL, botId: saved.bot_id, callId: saved.call_id, muted: saved.muted, phase: 'held', sheetOpen: true })
  void refreshHold()
}

export function startVoiceCallLifecycle(): () => void {
  const onVisibility = () => handleVoiceCallVisibility(runtimeDeps.foreground())
  const onPageHide = () => handleVoiceCallVisibility(false)
  const onPageShow = (e: PageTransitionEvent) => {
    if (e.persisted) handleVoiceCallVisibility(true)
  }
  const onOnline = () => recheckVoiceCall()
  document.addEventListener('visibilitychange', onVisibility)
  window.addEventListener('pagehide', onPageHide)
  window.addEventListener('pageshow', onPageShow)
  window.addEventListener('online', onOnline)
  return () => {
    document.removeEventListener('visibilitychange', onVisibility)
    window.removeEventListener('pagehide', onPageHide)
    window.removeEventListener('pageshow', onPageShow)
    window.removeEventListener('online', onOnline)
  }
}

export function toggleVoiceCallMute(): void {
  const cur = useVoiceCallStore.getState()
  if (!isVoiceCallLive(cur.phase) || cur.phase === 'ending') return
  const next = !cur.muted
  played.forget()
  unmuteUnconfirmed = !next
  if (cur.botId && cur.callId) writeCallIntent({ bot_id: cur.botId, call_id: cur.callId, muted: next, ending: false })
  useVoiceCallStore.setState({ muted: next })
  activeConn?.setMuted(next)
}

function acknowledged(callId: string): void {
  const cur = useVoiceCallStore.getState()
  if (cur.phase !== 'ending' || cur.callId !== callId) return
  const reason = endingThen
  if (reason) {
    endCall(reason, null)
    return
  }
  clearCallIntent()
  clearEndingTimer()
  clearCallCaptions()
  useVoiceCallStore.setState({ ...INITIAL })
}

function scheduleEndingRetry(): void {
  clearEndingTimer()
  if (endingAutoTries >= ENDING_AUTO_TRIES) return
  endingAutoTries += 1
  endingTimer = setTimeout(() => {
    endingTimer = null
    void attemptEnding()
  }, runtimeDeps.endingRetryMs)
}

async function attemptEnding(): Promise<void> {
  const cur = useVoiceCallStore.getState()
  if (cur.phase !== 'ending' || !cur.botId || !cur.callId || endingBusy) return
  const { botId, callId } = cur
  endingBusy = true
  clearEndingTimer()
  try {
    await runtimeDeps.hangupById(botId, callId)
    acknowledged(callId)
  } catch {
    const now = useVoiceCallStore.getState()
    if (now.phase === 'ending' && now.callId === callId) {
      useVoiceCallStore.setState({ endingFailed: true })
      persistIntent(true)
      scheduleEndingRetry()
    }
  } finally {
    endingBusy = false
  }
}

function beginEnding(reason: string | null): void {
  const cur = useVoiceCallStore.getState()
  if (!cur.botId || !cur.callId) {
    clearCallIntent()
    useVoiceCallStore.setState({ ...INITIAL })
    return
  }
  persistIntent(true)
  unmuteUnconfirmed = false
  storageUntrusted = false
  endingThen = reason
  clearRetry()
  clearDeadline()
  endingAutoTries = 0
  useVoiceCallStore.setState({
    phase: 'ending',
    holdUntil: null,
    holdPrompt: false,
    holdAway: false,
    holdRetry: null,
    audioGesture: false,
    endingFailed: false,
    attachedElsewhere: false,
    sheetOpen: true,
  })
  void attemptEnding()
}

export function hangupVoiceCall(): void {
  const cur = useVoiceCallStore.getState()
  if (cur.phase === 'ending') {
    endingAutoTries = 0
    clearEndingTimer()
    void attemptEnding()
    return
  }
  if (!isVoiceCallLive(cur.phase)) return
  const conn = activeConn
  if (cur.botId && cur.callId) persistIntent(true)
  activeGen++
  dropMedia()
  activeConn = null
  clearRetry()
  clearDeadline()
  pendingBackgroundHold = false
  conn?.hangup()
  beginEnding(null)
}

export function openVoiceCallSheet(): void {
  useVoiceCallStore.setState({ sheetOpen: true })
}

export function minimizeVoiceCallSheet(): void {
  useVoiceCallStore.setState({ sheetOpen: false })
}

export function openPhoneNotReady(botId: string): void {
  useVoiceCallStore.setState({ notReadyBotId: botId })
}

export function closePhoneNotReady(): void {
  useVoiceCallStore.setState({ notReadyBotId: null })
}

export function dismissVoiceCallEnded(): void {
  const cur = useVoiceCallStore.getState()
  if (isVoiceCallLive(cur.phase)) return
  clearCallCaptions()
  useVoiceCallStore.setState({ ...INITIAL })
}

export function stopVoiceCallMedia(): void {
  activeGen++
  dropMedia()
  activeConn?.close()
  activeConn = null
  clearRetry()
  clearDeadline()
  clearEndingTimer()
}

export function resetVoiceCallForTest(): void {
  stopVoiceCallMedia()
  clearCallCaptions()
  resetCallMicForTest()
  established = false
  pendingBackgroundHold = false
  resumeBusy = false
  statusBusy = false
  refreshQueued = false
  unmuteUnconfirmed = false
  storageUntrusted = false
  statusTries = 0
  resumeFails = 0
  endingBusy = false
  endingAutoTries = 0
  endingThen = null
  runtimeDeps = DEFAULT_RUNTIME
  useVoiceCallStore.setState({ ...INITIAL })
}
