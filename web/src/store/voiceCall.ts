import { create } from 'zustand'
import { connectVoiceCall, leavePhoneMode as apiLeavePhoneMode, type VoiceCallConnection, type VoiceCallServerState } from '../api/voiceCall'
import { acquireMic, releaseMic } from '../lib/micLock'
import { startBrowserCallAudio, type StartCallAudio, type VoiceCallAudio } from '../lib/voiceCallAudio'
import { currentVoiceSupport } from '../lib/voiceRecorder'
import { micFailure, type VoiceSupport } from '../lib/voiceInput'
import { MOCK_MODE } from '../api'
import { useStore } from './store'

export type VoiceCallPhase = 'idle' | VoiceCallServerState | 'reconnecting' | 'ended'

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
  startedAt: number | null
  reconnectUntil: number | null
  sheetOpen: boolean
  leavingBotId: string | null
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
  startedAt: null,
  reconnectUntil: null,
  sheetOpen: false,
  leavingBotId: null,
  notReadyBotId: null,
}

export const useVoiceCallStore = create<VoiceCallStoreState>(() => ({ ...INITIAL }))

export interface VoiceCallRuntimeDeps {
  support: () => VoiceSupport
  startAudio: StartCallAudio
  connect: typeof connectVoiceCall
  leavePhone: typeof apiLeavePhoneMode
  now: () => number
}

const startMockAudio: StartCallAudio = async () => ({
  play() {},
  stop() {},
})

const DEFAULT_RUNTIME: VoiceCallRuntimeDeps = {
  support: currentVoiceSupport,
  startAudio: MOCK_MODE ? startMockAudio : startBrowserCallAudio,
  connect: connectVoiceCall,
  leavePhone: apiLeavePhoneMode,
  now: () => Date.now(),
}

let runtimeDeps: VoiceCallRuntimeDeps = DEFAULT_RUNTIME
let activeConn: VoiceCallConnection | null = null
let activeAudio: VoiceCallAudio | null = null
let activeGen = 0

export function setVoiceCallDepsForTest(deps: Partial<VoiceCallRuntimeDeps> | null): void {
  runtimeDeps = deps ? { ...DEFAULT_RUNTIME, ...deps } : DEFAULT_RUNTIME
}

export function isVoiceCallLive(phase: VoiceCallPhase): boolean {
  return phase !== 'idle' && phase !== 'ended'
}

function teardownMedia(): void {
  activeAudio?.stop()
  activeAudio = null
  activeConn?.close()
  activeConn = null
  releaseMic('call')
}

export async function startVoiceCall(botId: string, botName: string, stopJobs = 0): Promise<void> {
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

  let audio: VoiceCallAudio
  try {
    audio = await runtimeDeps.startAudio({
      onFrame: (frame) => {
        if (activeGen !== gen) return
        activeConn?.sendAudio(frame)
      },
      onInterrupt: () => {
        if (activeGen !== gen) return
        const conn = activeConn
        activeGen++
        activeAudio?.stop()
        activeAudio = null
        activeConn = null
        releaseMic('call')
        conn?.hangup()
        useVoiceCallStore.setState({
          phase: 'ended',
          endedReason: 'audio_failed',
          reconnectUntil: null,
          sheetOpen: true,
        })
      },
    })
  } catch (e) {
    if (activeGen !== gen) return
    releaseMic('call')
    const fail = micFailure(e)
    const reason =
      fail === 'denied'
        ? 'mic_denied'
        : fail === 'no-device'
          ? 'mic_no_device'
          : fail === 'busy'
            ? 'mic_busy'
            : fail === 'unsupported'
              ? 'mic_unsupported'
              : 'audio_failed'
    useVoiceCallStore.setState({
      phase: 'ended',
      endedReason: reason,
      reconnectUntil: null,
      sheetOpen: true,
    })
    return
  }

  if (activeGen !== gen) {
    audio.stop()
    return
  }
  activeAudio = audio
  let answered = false

  activeConn = runtimeDeps.connect(botId, {
    onState(msg) {
      if (activeGen !== gen) return
      useVoiceCallStore.setState((s) => ({
        callId: msg.call_id || s.callId,
        phase: msg.state,
        muted: msg.muted,
        attention: msg.attention,
        reconnectUntil: null,
      }))
      if (!answered && (msg.state === 'listening' || msg.state === 'speaking')) {
        answered = true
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
    onReconnecting(untilMs) {
      if (activeGen !== gen) return
      useVoiceCallStore.setState({
        phase: 'reconnecting',
        reconnectUntil: untilMs,
      })
    },
    onAudio(frame) {
      if (activeGen !== gen) return
      activeAudio?.play(frame)
    },
    onEnded(msg) {
      if (activeGen !== gen) return
      activeAudio?.stop()
      activeAudio = null
      activeConn = null
      releaseMic('call')
      useVoiceCallStore.setState({
        phase: 'ended',
        endedReason: msg.reason,
        endedDetail: msg.detail ?? null,
        reconnectUntil: null,
        sheetOpen: true,
      })
    },
  }, undefined, stopJobs)
}

export function toggleVoiceCallMute(): void {
  const cur = useVoiceCallStore.getState()
  if (!isVoiceCallLive(cur.phase)) return
  const next = !cur.muted
  useVoiceCallStore.setState({ muted: next })
  activeConn?.setMuted(next)
}

export function hangupVoiceCall(): void {
  const cur = useVoiceCallStore.getState()
  if (!isVoiceCallLive(cur.phase)) return
  const conn = activeConn
  activeGen++
  activeAudio?.stop()
  activeAudio = null
  activeConn = null
  releaseMic('call')
  if (conn) {
    conn.hangup()
  }
  useVoiceCallStore.setState({
    phase: 'ended',
    endedReason: 'hangup',
    endedDetail: null,
    reconnectUntil: null,
  })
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

export async function leaveBotPhoneMode(botId: string): Promise<boolean> {
  if (useVoiceCallStore.getState().leavingBotId === botId) return false
  useVoiceCallStore.setState({ leavingBotId: botId })
  const cur = useVoiceCallStore.getState()
  if (isVoiceCallLive(cur.phase) && cur.botId === botId) {
    activeGen++
    teardownMedia()
    useVoiceCallStore.setState({
      phase: 'ended',
      endedReason: 'hangup',
      endedDetail: null,
      reconnectUntil: null,
      sheetOpen: false,
    })
  }
  try {
    const res = await runtimeDeps.leavePhone(botId)
    const nextMode = res.mode === 'off' ? 'off' : 'returning'
    useStore.setState((s) => ({
      bots: s.bots.map((b) =>
        b.id === botId && b.phone
          ? { ...b, phone: { ...b.phone, mode: nextMode, waiting: null, detail: null } }
          : b,
      ),
    }))
    return true
  } catch (e) {
    const msg = e instanceof Error ? e.message : String(e)
    useStore.getState().notify('error', msg)
    return false
  } finally {
    useVoiceCallStore.setState((s) => (s.leavingBotId === botId ? { leavingBotId: null } : {}))
  }
}

export function dismissVoiceCallEnded(): void {
  const cur = useVoiceCallStore.getState()
  if (isVoiceCallLive(cur.phase)) return
  useVoiceCallStore.setState({ ...INITIAL })
}

export function resetVoiceCallForTest(): void {
  activeGen++
  teardownMedia()
  runtimeDeps = DEFAULT_RUNTIME
  useVoiceCallStore.setState({ ...INITIAL })
}
