import { create } from 'zustand'
import { connectVoiceCall, fetchVoiceCallHold, hangupVoiceCallById, type VoiceCallCallbacks, type VoiceCallConnection, type VoiceCallHoldStatus, type VoiceCallServerState } from '../api/voiceCall'
import { acquireMic, releaseMic } from '../lib/micLock'
import { startBrowserCallAudio, type StartCallAudio, type VoiceCallAudio } from '../lib/voiceCallAudio'
import { forgetCallResume, readCallResume, rememberCallResume } from '../lib/voiceCallResume'
import { currentVoiceSupport } from '../lib/voiceRecorder'
import { micFailure, type VoiceSupport } from '../lib/voiceInput'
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
  endingSoonSecs: number | null
  endedReason: string | null
  endedDetail: string | null
  stillRecording: boolean
  macInput: 'other' | 'none' | null
  startedAt: number | null
  holdUntil: number | null
  holdPrompt: boolean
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
  endingSoonSecs: null,
  endedReason: null,
  endedDetail: null,
  stillRecording: false,
  macInput: null,
  startedAt: null,
  holdUntil: null,
  holdPrompt: false,
  audioGesture: false,
  endingFailed: false,
  attachedElsewhere: false,
  sheetOpen: false,
  notReadyBotId: null,
}

export const useVoiceCallStore = create<VoiceCallStoreState>(() => ({ ...INITIAL }))

export const VOICE_CALL_HOLD_LIMIT_MS = 10 * 60_000
const HOLD_RETRY_MS = 2_000
const MAX_HOLD_RETRIES = 5
const DEADLINE_SLACK_MS = 50

export interface VoiceCallRuntimeDeps {
  support: () => VoiceSupport
  startAudio: StartCallAudio
  connect: typeof connectVoiceCall
  now: () => number
  foreground: () => boolean
  holdStatus: (botId: string, callId: string) => Promise<VoiceCallHoldStatus | 'gone'>
  hangupById: (botId: string, callId: string) => Promise<'ok' | 'gone'>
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
  foreground: () => typeof document === 'undefined' || document.visibilityState !== 'hidden',
  holdStatus: fetchVoiceCallHold,
  hangupById: hangupVoiceCallById,
}

let runtimeDeps: VoiceCallRuntimeDeps = DEFAULT_RUNTIME
let activeConn: VoiceCallConnection | null = null
let activeAudio: VoiceCallAudio | null = null
let activeGen = 0
let established = false
let pendingBackgroundHold = false
let resumeBusy = false
let statusBusy = false
let refreshQueued = false
let adoptDaemonMute = false
let statusTries = 0
let resumeFails = 0
let retryTimer: ReturnType<typeof setTimeout> | null = null
let deadlineTimer: ReturnType<typeof setTimeout> | null = null

export function setVoiceCallDepsForTest(deps: Partial<VoiceCallRuntimeDeps> | null): void {
  runtimeDeps = deps ? { ...DEFAULT_RUNTIME, ...deps } : DEFAULT_RUNTIME
}

export function isVoiceCallLive(phase: VoiceCallPhase): boolean {
  return phase !== 'idle' && phase !== 'ended'
}

function dropMedia(): void {
  activeAudio?.stop()
  activeAudio = null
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

function scheduleDeadline(): void {
  clearDeadline()
  const until = useVoiceCallStore.getState().holdUntil
  if (until === null) return
  deadlineTimer = setTimeout(() => {
    deadlineTimer = null
    if (useVoiceCallStore.getState().phase === 'held') void refreshHold()
  }, Math.max(0, until - runtimeDeps.now()) + DEADLINE_SLACK_MS)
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
  clearDeadline()
  pendingBackgroundHold = false
  forgetCallResume()
  useVoiceCallStore.setState({
    phase: 'ended',
    endedReason: reason,
    endedDetail: detail,
    holdUntil: null,
    holdPrompt: false,
    audioGesture: false,
    endingFailed: false,
    attachedElsewhere: false,
    sheetOpen: true,
    ...extra,
  })
}

function enterHeld(): void {
  const cur = useVoiceCallStore.getState()
  if (!cur.botId || !cur.callId) {
    endCall('phone_lost', null)
    return
  }
  activeGen++
  activeConn = null
  pendingBackgroundHold = false
  dropMedia()
  useVoiceCallStore.setState({
    phase: 'held',
    holdUntil: runtimeDeps.now() + VOICE_CALL_HOLD_LIMIT_MS,
    holdPrompt: false,
    audioGesture: false,
  })
  scheduleDeadline()
  if (!runtimeDeps.foreground() || resumeFails >= MAX_HOLD_RETRIES) return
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
  clearDeadline()
  useVoiceCallStore.setState({
    phase: 'held',
    holdPrompt: false,
    audioGesture: false,
    attachedElsewhere: true,
    sheetOpen: true,
  })
}

function scheduleHoldRetry(): void {
  clearRetry()
  retryTimer = setTimeout(() => void refreshHold(), HOLD_RETRY_MS)
}

function flushRefresh(): void {
  if (!refreshQueued) return
  refreshQueued = false
  if (useVoiceCallStore.getState().phase === 'held') void refreshHold()
}

async function refreshHold(): Promise<void> {
  const cur0 = useVoiceCallStore.getState()
  if (cur0.phase !== 'held' || !cur0.botId || !cur0.callId || cur0.attachedElsewhere) return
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
    if (!st.held) {
      if (past) {
        endCall('hold_expired', null)
        return
      }
      statusTries += 1
      if (statusTries <= MAX_HOLD_RETRIES) scheduleHoldRetry()
      else enterAttachedElsewhere()
      return
    }
    if (st.remainingSeconds <= 0) {
      endCall('hold_expired', null)
      return
    }
    statusTries = 0
    const muted = adoptDaemonMute && typeof st.muted === 'boolean' ? st.muted : cur.muted
    adoptDaemonMute = false
    useVoiceCallStore.setState({
      muted,
      holdUntil: runtimeDeps.now() + st.remainingSeconds * 1000,
      holdPrompt: st.confirmationRequired,
      sheetOpen: st.confirmationRequired && !cur.holdPrompt ? true : cur.sheetOpen,
    })
    rememberCallResume(botId, callId, muted)
    scheduleDeadline()
    auto = !st.confirmationRequired && runtimeDeps.foreground()
  } catch {
    const cur = useVoiceCallStore.getState()
    if (cur.phase !== 'held' || cur.callId !== callId) return
    statusTries += 1
    if (cur.holdUntil !== null && runtimeDeps.now() >= cur.holdUntil) endCall('hold_expired', null)
    else if (statusTries <= MAX_HOLD_RETRIES) scheduleHoldRetry()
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
      if (msg.call_id) rememberCallResume(botId, msg.call_id, msg.muted)
      statusTries = 0
      resumeFails = 0
      clearDeadline()
      useVoiceCallStore.setState((s) => ({
        callId: msg.call_id || s.callId,
        phase: msg.state,
        muted: msg.muted,
        attention: msg.attention,
        holdUntil: null,
        holdPrompt: false,
      }))
      if (!established && (msg.state === 'listening' || msg.state === 'speaking')) {
        established = true
        if (pendingBackgroundHold || !runtimeDeps.foreground()) {
          pendingBackgroundHold = false
          holdVoiceCallForBackground()
          return
        }
        if (msg.state === 'listening') activeAudio?.connected?.()
      }
    },
    onNotice(msg) {
      if (activeGen !== gen) return
      if (msg.code === 'ending_soon') {
        useVoiceCallStore.setState({ endingSoonSecs: msg.seconds ?? 60 })
      } else if (msg.code === 'tools_blocked') {
        useVoiceCallStore.setState({ toolsBlocked: true })
      }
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
      activeAudio?.play(frame)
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
      forgetCallResume()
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
  return runtimeDeps.startAudio({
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
      activeAudio = audio
    },
    (e) => {
      if (activeGen !== gen) return
      const conn = activeConn
      activeGen++
      activeConn = null
      conn?.close()
      releaseMic('call')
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
  pendingBackgroundHold = false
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

  const pressedAt = runtimeDeps.now()
  let micStarted: (ms: number) => void = () => {}
  let micFailed: () => void = () => {}
  const micReady = new Promise<number>((resolve, reject) => {
    micStarted = resolve
    micFailed = () => reject(new Error('microphone'))
  })
  micReady.catch(() => undefined)

  activeConn = runtimeDeps.connect(botId, callbacksFor(gen, botId, botName), undefined, micReady)

  let audio: VoiceCallAudio
  try {
    audio = await openMedia(gen)
  } catch (e) {
    micFailed()
    if (activeGen !== gen) return
    activeConn?.close()
    activeConn = null
    releaseMic('call')
    endCall(micEndReason(e), null)
    return
  }

  if (activeGen !== gen) {
    micFailed()
    audio.stop()
    return
  }
  if (!runtimeDeps.foreground()) {
    audio.stop()
    releaseMic('call')
    pendingBackgroundHold = true
    micStarted(runtimeDeps.now() - pressedAt)
    return
  }
  activeAudio = audio
  micStarted(runtimeDeps.now() - pressedAt)
}

export async function resumeHeldVoiceCall(confirm: boolean): Promise<void> {
  const cur = useVoiceCallStore.getState()
  const { botId, callId, muted } = cur
  if (cur.phase !== 'held' || !botId || !callId || cur.attachedElsewhere || resumeBusy) return
  const botName = cur.botName ?? botId
  resumeBusy = true
  clearRetry()
  clearDeadline()
  try {
    const gen = ++activeGen
    acquireMic('call', () => {
      if (activeGen === gen) hangupVoiceCall()
    })
    useVoiceCallStore.setState({ phase: 'connecting', holdPrompt: false, audioGesture: false })
    rememberCallResume(botId, callId, muted)
    activeConn = runtimeDeps.connect(botId, callbacksFor(gen, botId, botName), undefined, undefined, { callId, confirm, muted })

    let audio: VoiceCallAudio
    try {
      audio = await openMedia(gen)
    } catch (e) {
      if (activeGen !== gen) return
      const conn = activeConn
      activeGen++
      activeConn = null
      conn?.close()
      releaseMic('call')
      void runtimeDeps.hangupById(botId, callId).catch(() => undefined)
      endCall(micEndReason(e), null)
      return
    }

    if (activeGen !== gen) {
      audio.stop()
      return
    }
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
  if (cur.phase === 'held') {
    resumeFails = 0
    void refreshHold()
    return
  }
  if (pendingBackgroundHold && activeConn && isVoiceCallLive(cur.phase) && cur.phase !== 'ending') {
    pendingBackgroundHold = false
    restartMedia()
  }
}

export function restoreHeldVoiceCall(): void {
  const saved = readCallResume()
  if (!saved || isVoiceCallLive(useVoiceCallStore.getState().phase)) return
  established = true
  pendingBackgroundHold = false
  activeGen++
  statusTries = 0
  resumeFails = 0
  adoptDaemonMute = true
  useVoiceCallStore.setState({
    ...INITIAL,
    botId: saved.bot_id,
    callId: saved.call_id,
    muted: saved.muted ?? true,
    phase: 'held',
    sheetOpen: true,
  })
  void refreshHold()
}

export function startVoiceCallLifecycle(): () => void {
  const onVisibility = () => handleVoiceCallVisibility(runtimeDeps.foreground())
  const onPageHide = () => handleVoiceCallVisibility(false)
  const onPageShow = (e: PageTransitionEvent) => {
    if (e.persisted) handleVoiceCallVisibility(true)
  }
  document.addEventListener('visibilitychange', onVisibility)
  window.addEventListener('pagehide', onPageHide)
  window.addEventListener('pageshow', onPageShow)
  return () => {
    document.removeEventListener('visibilitychange', onVisibility)
    window.removeEventListener('pagehide', onPageHide)
    window.removeEventListener('pageshow', onPageShow)
  }
}

export function toggleVoiceCallMute(): void {
  const cur = useVoiceCallStore.getState()
  if (!isVoiceCallLive(cur.phase) || cur.phase === 'ending') return
  const next = !cur.muted
  useVoiceCallStore.setState({ muted: next })
  activeConn?.setMuted(next)
  if (cur.botId && cur.callId) rememberCallResume(cur.botId, cur.callId, next)
}

function endRemote(botId: string, callId: string): Promise<void> {
  return runtimeDeps.hangupById(botId, callId).then(
    () => {
      const cur = useVoiceCallStore.getState()
      if (cur.phase !== 'ending' || cur.callId !== callId) return
      forgetCallResume()
      useVoiceCallStore.setState({ ...INITIAL })
    },
    () => {
      const cur = useVoiceCallStore.getState()
      if (cur.phase !== 'ending' || cur.callId !== callId) return
      useVoiceCallStore.setState({ endingFailed: true })
    },
  )
}

export function hangupVoiceCall(): void {
  const cur = useVoiceCallStore.getState()
  if (cur.phase === 'ending') {
    if (cur.botId && cur.callId) {
      useVoiceCallStore.setState({ endingFailed: false })
      void endRemote(cur.botId, cur.callId)
    }
    return
  }
  if (!isVoiceCallLive(cur.phase)) return
  const conn = activeConn
  const reachable = conn ? (conn.isOpen ? conn.isOpen() : true) : false
  const remote = cur.botId && cur.callId && (cur.phase === 'held' || resumeBusy || !reachable) ? { botId: cur.botId, callId: cur.callId } : null
  activeGen++
  dropMedia()
  activeConn = null
  clearRetry()
  clearDeadline()
  pendingBackgroundHold = false
  conn?.hangup()
  if (!remote) {
    forgetCallResume()
    useVoiceCallStore.setState({ ...INITIAL })
    return
  }
  useVoiceCallStore.setState({ phase: 'ending', holdUntil: null, holdPrompt: false, audioGesture: false, endingFailed: false, attachedElsewhere: false, sheetOpen: true })
  void endRemote(remote.botId, remote.callId)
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
  useVoiceCallStore.setState({ ...INITIAL })
}

export function resetVoiceCallForTest(): void {
  activeGen++
  dropMedia()
  activeConn?.close()
  activeConn = null
  clearRetry()
  clearDeadline()
  established = false
  pendingBackgroundHold = false
  resumeBusy = false
  statusBusy = false
  refreshQueued = false
  adoptDaemonMute = false
  statusTries = 0
  resumeFails = 0
  forgetCallResume()
  runtimeDeps = DEFAULT_RUNTIME
  useVoiceCallStore.setState({ ...INITIAL })
}
